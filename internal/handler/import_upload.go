package handler

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"github.com/houzin/webnote/internal/importutil"
)

const (
	// importChunkSize 是前端每段上傳的大小；後端單次請求也只收這麼多。
	importChunkSize = importutil.CopyBufferSize
	// importUploadIdleTTL 是上傳中斷後暫存檔保留的時間。
	importUploadIdleTTL = 30 * time.Minute
	// importUploadsPerUser 限制同一使用者同時進行中的上傳數，避免暫存目錄被塞滿。
	importUploadsPerUser = 2
)

var (
	errImportUploadNotFound = errors.New("上傳工作不存在或已逾時，請重新選擇檔案")
	errImportUploadBusy     = errors.New("已有其他匯入檔案正在上傳，請稍後再試")
	errImportOffsetMismatch = errors.New("上傳位置不一致")
	errImportUploadOverflow = errors.New("上傳資料超過宣告的檔案大小")
	errImportUploadPartial  = errors.New("檔案尚未上傳完成")
)

var importChunkBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, importChunkSize)
		return &b
	},
}

type importUpload struct {
	mu       sync.Mutex
	id       string
	owner    string
	format   string
	fileName string
	path     string
	file     *os.File
	size     int64
	received int64
	touched  time.Time
}

type importUploadStore struct {
	mu    sync.Mutex
	items map[string]*importUpload
}

func newImportUploadStore() *importUploadStore {
	return &importUploadStore{items: map[string]*importUpload{}}
}

// create 建立上傳工作與暫存檔。
func (s *importUploadStore) create(owner, format, fileName string, size int64) (*importUpload, error) {
	s.sweep()

	s.mu.Lock()
	active := 0
	for _, u := range s.items {
		if u.owner == owner {
			active++
		}
	}
	s.mu.Unlock()
	if active >= importUploadsPerUser {
		return nil, errImportUploadBusy
	}

	f, err := os.CreateTemp("", "webnote-import-*."+format)
	if err != nil {
		return nil, err
	}
	var idb [16]byte
	if _, err := rand.Read(idb[:]); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	u := &importUpload{
		id:       hex.EncodeToString(idb[:]),
		owner:    owner,
		format:   format,
		fileName: fileName,
		path:     f.Name(),
		file:     f,
		size:     size,
		touched:  time.Now(),
	}
	s.mu.Lock()
	s.items[u.id] = u
	s.mu.Unlock()
	return u, nil
}

func (s *importUploadStore) get(id, owner string) (*importUpload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.items[id]
	if !ok || u.owner != owner {
		return nil, errImportUploadNotFound
	}
	return u, nil
}

// take 取出已上傳完成的工作並移出暫存區；呼叫端負責在轉換後刪除暫存檔。
func (s *importUploadStore) take(id, owner string) (*importUpload, error) {
	u, err := s.get(id, owner)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	// 取 map 之後、鎖到 u.mu 之前可能已被 cancel 丟棄。
	if u.file == nil {
		return nil, errImportUploadNotFound
	}
	if u.received != u.size {
		return nil, errImportUploadPartial
	}
	s.mu.Lock()
	delete(s.items, id)
	s.mu.Unlock()
	_ = u.file.Close()
	u.file = nil
	return u, nil
}

func (s *importUploadStore) cancel(id, owner string) {
	u, err := s.get(id, owner)
	if err != nil {
		return
	}
	s.mu.Lock()
	delete(s.items, id)
	s.mu.Unlock()
	u.mu.Lock()
	u.discard()
	u.mu.Unlock()
}

// sweep 清掉閒置過久的上傳（使用者關掉頁面、網路斷線）。
func (s *importUploadStore) sweep() {
	cutoff := time.Now().Add(-importUploadIdleTTL)
	var stale []*importUpload
	s.mu.Lock()
	for id, u := range s.items {
		if u.mu.TryLock() {
			if u.touched.Before(cutoff) {
				delete(s.items, id)
				stale = append(stale, u)
				continue
			}
			u.mu.Unlock()
		}
	}
	s.mu.Unlock()
	for _, u := range stale {
		u.discard()
		u.mu.Unlock()
	}
}

// discard 關閉並刪除暫存檔；呼叫端須持有 u.mu。
// 已被 take 取走（u.file 已為 nil）的工作不可再刪檔，否則會刪掉轉換中的檔案。
func (u *importUpload) discard() {
	if u.file == nil {
		return
	}
	_ = u.file.Close()
	u.file = nil
	_ = os.Remove(u.path)
}

// writeChunk 把 offset 起的一段資料寫入暫存檔，回傳目前已收到的位元組數。
// offset 小於已收到量時（前一次回應遺失後重送）會略過重疊的部分，讓重試具冪等性。
func (u *importUpload) writeChunk(offset int64, body io.Reader) (int64, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.touched = time.Now()
	if u.file == nil {
		return u.received, errImportUploadNotFound
	}
	if offset > u.received || offset < 0 {
		return u.received, errImportOffsetMismatch
	}
	if skip := u.received - offset; skip > 0 {
		if _, err := io.CopyN(io.Discard, body, skip); err != nil {
			if errors.Is(err, io.EOF) {
				return u.received, nil
			}
			return u.received, err
		}
	}

	bufp := importChunkBufPool.Get().(*[]byte)
	defer importChunkBufPool.Put(bufp)

	remaining := u.size - u.received
	w := io.NewOffsetWriter(u.file, u.received)
	n, err := io.CopyBuffer(w, io.LimitReader(body, remaining), *bufp)
	u.received += n
	if err != nil {
		return u.received, err
	}
	if u.received == u.size {
		var probe [1]byte
		n, probeErr := body.Read(probe[:])
		if n > 0 {
			return u.received, errImportUploadOverflow
		}
		if probeErr != nil && !errors.Is(probeErr, io.EOF) {
			return u.received, probeErr
		}
	}
	return u.received, nil
}
