package fswatcher

import (
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

type Action string

const (
	ActionUpsert Action = "upsert"
	ActionDelete Action = "delete"
)

type ChangeEvent struct {
	RelPath string
	Action  Action
}

// Watcher 遞迴監聽筆記庫目錄變更，內建忽略目錄過濾與防抖（Debounce）機制
type Watcher struct {
	rootPath   string
	ignoreDirs map[string]struct{}
	debounce   time.Duration
	onChange   func(ChangeEvent)

	fsw    *fsnotify.Watcher
	mu     sync.Mutex
	timers map[string]*time.Timer
}

func New(rootPath string, ignoreDirs []string, debounce time.Duration, onChange func(ChangeEvent)) (*Watcher, error) {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}

	ig := make(map[string]struct{}, len(ignoreDirs))
	for _, d := range ignoreDirs {
		ig[strings.ToLower(strings.TrimSpace(d))] = struct{}{}
	}
	if debounce <= 0 {
		debounce = 300 * time.Millisecond
	}

	w := &Watcher{
		rootPath:   filepath.Clean(rootPath),
		ignoreDirs: ig,
		debounce:   debounce,
		onChange:   onChange,
		fsw:        fsw,
		timers:     make(map[string]*time.Timer),
	}

	if err := w.addRecursive(w.rootPath); err != nil {
		_ = fsw.Close()
		return nil, err
	}
	return w, nil
}

func (w *Watcher) Start(ctx context.Context) {
	go func() {
		defer w.fsw.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-w.fsw.Events:
				if !ok {
					return
				}
				w.handleRawEvent(ev)
			case err, ok := <-w.fsw.Errors:
				if !ok {
					return
				}
				slog.Warn("fswatcher error", "err", err)
			}
		}
	}()
}

func (w *Watcher) handleRawEvent(ev fsnotify.Event) {
	cleanPath := filepath.Clean(ev.Name)
	base := filepath.Base(cleanPath)

	// 忽略暫存檔與隱藏系統檔
	if strings.HasPrefix(base, ".") || strings.HasSuffix(base, "~") || strings.Contains(base, ".webnote-tmp-") {
		return
	}

	rel, err := filepath.Rel(w.rootPath, cleanPath)
	if err != nil || strings.HasPrefix(rel, "..") {
		return
	}
	relSlash := filepath.ToSlash(rel)
	if w.shouldIgnoreRelPath(relSlash) {
		return
	}

	// 若新建的是資料夾，動態加入遞迴監聽
	if ev.Has(fsnotify.Create) {
		if info, err := os.Stat(cleanPath); err == nil && info.IsDir() {
			_ = w.addRecursive(cleanPath)
			return
		}
	}

	// 僅針對 .md 筆記檔觸發索引變更
	if !strings.EqualFold(filepath.Ext(cleanPath), ".md") {
		return
	}

	var action Action
	switch {
	case ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename):
		if _, err := os.Stat(cleanPath); os.IsNotExist(err) {
			action = ActionDelete
		} else {
			action = ActionUpsert
		}
	case ev.Has(fsnotify.Create) || ev.Has(fsnotify.Write):
		action = ActionUpsert
	default:
		return
	}

	w.schedule(relSlash, action)
}

func (w *Watcher) schedule(relSlash string, action Action) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if t, ok := w.timers[relSlash]; ok {
		t.Stop()
	}
	w.timers[relSlash] = time.AfterFunc(w.debounce, func() {
		w.mu.Lock()
		delete(w.timers, relSlash)
		w.mu.Unlock()

		// 執行前再次確認檔案是否存在，修正 Rename/Write 順序競爭
		abs := filepath.Join(w.rootPath, filepath.FromSlash(relSlash))
		finalAction := action
		if _, err := os.Stat(abs); os.IsNotExist(err) {
			finalAction = ActionDelete
		} else {
			finalAction = ActionUpsert
		}

		if w.onChange != nil {
			w.onChange(ChangeEvent{
				RelPath: relSlash,
				Action:  finalAction,
			})
		}
	})
}

// ReleaseDir 移除 absDir 及其子目錄的監聽。Windows 上 fsnotify 會持有目錄 handle，
// 不先釋放的話資料夾無法改名或移動（Access denied）。
func (w *Watcher) ReleaseDir(absDir string) {
	_ = filepath.WalkDir(absDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		_ = w.fsw.Remove(path)
		return nil
	})
}

// WatchDir 重新加入 absDir 及其子目錄的監聽（用於 ReleaseDir 之後的操作失敗時還原監聽）。
func (w *Watcher) WatchDir(absDir string) {
	_ = w.addRecursive(absDir)
}

func (w *Watcher) addRecursive(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		if path != w.rootPath {
			name := strings.ToLower(d.Name())
			if strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			if _, ignored := w.ignoreDirs[name]; ignored {
				return filepath.SkipDir
			}
		}
		if watchErr := w.fsw.Add(path); watchErr != nil {
			slog.Warn("failed to watch directory", "path", path, "err", watchErr)
		}
		return nil
	})
}

func (w *Watcher) shouldIgnoreRelPath(relSlash string) bool {
	parts := strings.Split(relSlash, "/")
	for _, p := range parts {
		lp := strings.ToLower(p)
		if strings.HasPrefix(lp, ".") {
			return true
		}
		if _, ignored := w.ignoreDirs[lp]; ignored {
			return true
		}
	}
	return false
}
