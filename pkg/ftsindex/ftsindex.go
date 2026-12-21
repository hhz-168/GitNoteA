package ftsindex

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

// 縮圖快取狀態（存在 notes_meta.thumb_status；實體 JPEG 在索引 DB 旁 thumbs/）
const (
	ThumbPending = "pending" // 有來源圖，尚未產生／已失效
	ThumbReady   = "ready"   // 快取檔已就緒
	ThumbNone    = "none"    // 無圖或產生失敗
)

// IndexedDocument 代表寫入 SQLite 索引與快取表的單篇筆記紀錄
type IndexedDocument struct {
	Path           string   `json:"path"`
	Title          string   `json:"title"`
	Notebook       string   `json:"notebook"`
	Tags           []string `json:"tags"`
	Starred        bool     `json:"starred"`
	Created        string   `json:"created"`
	Modified       string   `json:"modified"`
	Excerpt        string   `json:"excerpt"`
	PlainText      string   `json:"-"`
	ThumbnailAsset string   `json:"thumbnailAsset,omitempty"`
	ThumbStatus    string   `json:"thumbStatus,omitempty"` // pending | ready | none
	HasAttachments bool     `json:"hasAttachments"`
	IsPrivate      bool     `json:"isPrivate"`
	ETag           string   `json:"etag"`
	MTimeUnix      int64    `json:"mtimeUnix"`
}

// ListFilter 筆記列表查詢參數
type ListFilter struct {
	Notebook       string
	Tag            string
	OnlyStarred    bool
	Query          string
	SortBy         string // modified | created | title
	SortDir        string // asc | desc
	IncludePrivate bool
	Offset         int
	Limit          int
}

// SearchScope 限制全文檢索可命中的路徑範圍，用於分享閱讀（避免外洩未分享的筆記）。
// 空值代表不限制（僅供本人工作區使用）。
type SearchScope struct {
	// ExactPath 只命中這一篇（單篇筆記分享）
	ExactPath string
	// PathPrefix 命中這個目錄本身與其下所有子目錄（目錄分享）
	PathPrefix string
	// Notebook 限定筆記本（含其子目錄），對應「篩選這個清單」
	Notebook string
	// Tag 限定標籤（不分大小寫）
	Tag string
	// OnlyStarred 僅限星號筆記
	OnlyStarred bool
}

// IsEmpty 回報是否未設任何限制
func (sc SearchScope) IsEmpty() bool {
	return strings.Trim(sc.ExactPath, "/ ") == "" &&
		strings.Trim(sc.PathPrefix, "/ ") == "" &&
		strings.TrimSpace(sc.Notebook) == "" &&
		strings.TrimSpace(sc.Tag) == "" &&
		!sc.OnlyStarred
}

// where 產生 SQL 條件並回傳對應參數；未設限制時回傳空字串
func (sc SearchScope) where(alias string) (string, []any) {
	var conds []string
	var args []any
	if exact := strings.Trim(sc.ExactPath, "/"); exact != "" {
		conds = append(conds, alias+".path = ? COLLATE NOCASE")
		args = append(args, exact)
	} else if prefix := strings.Trim(sc.PathPrefix, "/"); prefix != "" {
		conds = append(conds, "("+alias+".path = ? COLLATE NOCASE OR "+alias+".path LIKE ?)")
		args = append(args, prefix, prefix+"/%")
	}
	if nb := strings.TrimSpace(sc.Notebook); nb != "" {
		conds = append(conds, "("+alias+".notebook = ? OR "+alias+".notebook LIKE ?)")
		args = append(args, nb, nb+"/%")
	}
	if tag := strings.TrimSpace(sc.Tag); tag != "" {
		conds = append(conds, `EXISTS (SELECT 1 FROM json_each(`+alias+`.tags_json) WHERE LOWER(value) = LOWER(?))`)
		args = append(args, tag)
	}
	if sc.OnlyStarred {
		conds = append(conds, alias+".starred = 1")
	}
	if len(conds) == 0 {
		return "", nil
	}
	return "AND " + strings.Join(conds, " AND "), args
}

// SearchHit 全文檢索命中結果
type SearchHit struct {
	Path      string   `json:"path"`
	Title     string   `json:"title"`
	Notebook  string   `json:"notebook"`
	Tags      []string `json:"tags"`
	Modified  string   `json:"modified"`
	Snippet   string   `json:"snippet"`
	IsPrivate bool     `json:"isPrivate"`
	// MatchCount 為內文中所有關鍵字出現的總次數（不分大小寫、去重後的詞各自計算後加總），
	// 與編輯器內「上一個／下一個符合」的計數口徑一致，供搜尋面板顯示「N 處符合」。
	MatchCount int `json:"matchCount"`
}

// countTermOccurrences 計算內文中所有關鍵字的出現次數。
// 關鍵字先轉小寫並去重（與前端 normalizeSearchTerms 相同），各自做非重疊子字串計數後加總。
func countTermOccurrences(body string, tokens []string) int {
	if body == "" || len(tokens) == 0 {
		return 0
	}
	lowerBody := strings.ToLower(body)
	seen := make(map[string]struct{}, len(tokens))
	total := 0
	for _, tok := range tokens {
		term := strings.ToLower(strings.TrimSpace(tok))
		if term == "" {
			continue
		}
		if _, dup := seen[term]; dup {
			continue
		}
		seen[term] = struct{}{}
		total += strings.Count(lowerBody, term)
	}
	return total
}

// TagCount 標籤統計
type TagCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Store 封裝 SQLite FTS5 全文檢索與列表快取（純 Go modernc.org/sqlite）
type Store struct {
	db        *sql.DB
	dbPath    string
	thumbsDir string
	mu        sync.RWMutex
	// writesSinceCheckpoint：累計寫入次數，達門檻後做 PASSIVE checkpoint，避免 WAL 無限膨脹
	writesSinceCheckpoint atomic.Int32
	// needsFullRebuild：migrate 剛加上只能從 frontmatter 回填的欄位（如 starred）時為 true
	needsFullRebuild atomic.Bool
}

// Open 開啟或建立索引資料庫（啟用 WAL 模式與 FTS5 trigram 分詞器）
func Open(dbPath string) (*Store, error) {
	thumbsDir := ""
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("mkdir index dir: %w", err)
		}
		thumbsDir = filepath.Join(filepath.Dir(dbPath), "thumbs")
	} else {
		thumbsDir = filepath.Join(os.TempDir(), "webnote-thumbs-memory")
	}

	dsn := dbPath
	if dbPath != ":memory:" {
		// wal_autocheckpoint：約 1000 pages（~4MB）自動 checkpoint，避免長駐連線讓 WAL 脹到數百 MB
		dsn = fmt.Sprintf(
			"file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=wal_autocheckpoint(1000)",
			filepath.ToSlash(dbPath),
		)
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	s := &Store{db: db, dbPath: dbPath, thumbsDir: thumbsDir}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	// 開啟時用 PASSIVE 輕量合併即可；TRUNCATE 留給全量 Rebuild。
	// 熱路徑（快速切庫重開 index.db）若做 TRUNCATE，易與尚未釋放的舊連線互卡。
	if dbPath != ":memory:" {
		_ = s.Checkpoint(false)
	}
	return s, nil
}

// ThumbsDir 回傳縮圖快取目錄（與 index.db 同層的 thumbs/）。
func (s *Store) ThumbsDir() string {
	return s.thumbsDir
}

func (s *Store) Close() error {
	return s.db.Close()
}

// Checkpoint 將 WAL 合併回主庫。truncate=true 時嘗試截斷 WAL 檔（啟動／全量重建後用）。
func (s *Store) Checkpoint(truncate bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	mode := "PASSIVE"
	if truncate {
		mode = "TRUNCATE"
	}
	_, err := s.db.Exec(`PRAGMA wal_checkpoint(` + mode + `)`)
	if err == nil {
		s.writesSinceCheckpoint.Store(0)
	}
	return err
}

// maybeCheckpointLocked 在已持有寫鎖的情況下，寫入達門檻則做 PASSIVE checkpoint。
func (s *Store) maybeCheckpointLocked() {
	if s.writesSinceCheckpoint.Add(1) < 64 {
		return
	}
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(PASSIVE)`)
	s.writesSinceCheckpoint.Store(0)
}

// CountMeta 回傳 notes_meta 筆數（用來判斷索引是否為空，以便走增量 Sync）。
func (s *Store) CountMeta() (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM notes_meta`).Scan(&n)
	return n, err
}

// WALInfo 回傳目前 WAL 狀態（busy, logPages, checkpointedPages），供健康檢查。
// 會順帶做一次 PASSIVE checkpoint（不截斷檔案）。
func (s *Store) WALInfo() (busy, logPages, checkpointed int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err = s.db.QueryRow(`PRAGMA wal_checkpoint(PASSIVE)`).Scan(&busy, &logPages, &checkpointed)
	return busy, logPages, checkpointed, err
}

func (s *Store) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS notes_meta (
	path TEXT PRIMARY KEY,
	title TEXT NOT NULL,
	notebook TEXT NOT NULL,
	tags_json TEXT NOT NULL,
	tags_text TEXT NOT NULL,
	created TEXT NOT NULL,
	modified TEXT NOT NULL,
	excerpt TEXT NOT NULL,
	body_plain TEXT NOT NULL,
	thumbnail_asset TEXT NOT NULL DEFAULT '',
	thumb_status TEXT NOT NULL DEFAULT '',
	has_attachments INTEGER NOT NULL DEFAULT 0,
	is_private INTEGER NOT NULL DEFAULT 0,
	starred INTEGER NOT NULL DEFAULT 0,
	etag TEXT NOT NULL,
	mtime_unix INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_notes_notebook ON notes_meta(notebook);
CREATE INDEX IF NOT EXISTS idx_notes_modified ON notes_meta(modified DESC);
CREATE INDEX IF NOT EXISTS idx_notes_private ON notes_meta(is_private);

CREATE VIRTUAL TABLE IF NOT EXISTS notes_fts USING fts5(
	path UNINDEXED,
	title,
	tags_text,
	body,
	tokenize='trigram'
);
`
	_, err := s.db.Exec(schema)
	if err != nil {
		return fmt.Errorf("migrate fts5 schema: %w", err)
	}
	if _, err := s.ensureColumn("notes_meta", "thumb_status", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// 舊列：有來源圖 → pending（捲到再產）；無圖 → none
	_, _ = s.db.Exec(`
UPDATE notes_meta
SET thumb_status = CASE
	WHEN TRIM(COALESCE(thumbnail_asset, '')) = '' THEN 'none'
	ELSE 'pending'
END
WHERE thumb_status IS NULL OR TRIM(thumb_status) = ''
`)
	// 舊庫的 CREATE TABLE IF NOT EXISTS 不會補欄；必須先 ALTER，再建索引
	// （若把 INDEX 放進上面 schema 字串，舊庫會在欄位出現前就炸：no such column: starred）
	addedStarred, err := s.ensureColumn("notes_meta", "starred", `INTEGER NOT NULL DEFAULT 0`)
	if err != nil {
		return err
	}
	if addedStarred {
		// starred 只能從 frontmatter 回填；增量 Sync 會跳過未變檔，必須強制全量重建
		s.needsFullRebuild.Store(true)
	}
	_, _ = s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_notes_starred ON notes_meta(starred)`)
	return nil
}

// NeedsFullRebuild 回報 migrate 是否要求下次索引走全量重建（例如新加 starred 欄）。
func (s *Store) NeedsFullRebuild() bool {
	return s.needsFullRebuild.Load()
}

// ClearNeedsFullRebuild 在 RebuildIndex 完成後清除標記。
func (s *Store) ClearNeedsFullRebuild() {
	s.needsFullRebuild.Store(false)
}

// ensureColumn 若欄位已存在回傳 (false, nil)；剛 ALTER 加上則 (true, nil)。
func (s *Store) ensureColumn(table, column, decl string) (bool, error) {
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, fmt.Errorf("pragma table_info %s: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return false, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	_, err = s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + decl)
	if err != nil {
		return false, fmt.Errorf("add column %s.%s: %w", table, column, err)
	}
	return true, nil
}

// Upsert 新增或更新單篇筆記索引
func (s *Store) Upsert(doc IndexedDocument) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := upsertTx(tx, doc); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.maybeCheckpointLocked()
	return nil
}

// ReplaceAll 全量批次重建或差異同步索引
func (s *Store) ReplaceAll(docs []IndexedDocument) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM notes_meta`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM notes_fts`); err != nil {
		return err
	}

	for _, doc := range docs {
		if err := upsertTx(tx, doc); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// 全量重建後截斷 WAL，避免數百 MB 殘留拖慢後續 List
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	s.writesSinceCheckpoint.Store(0)
	return nil
}

func normalizeThumbStatus(doc *IndexedDocument) {
	switch doc.ThumbStatus {
	case ThumbPending, ThumbReady, ThumbNone:
		return
	}
	if strings.TrimSpace(doc.ThumbnailAsset) == "" {
		doc.ThumbStatus = ThumbNone
	} else {
		doc.ThumbStatus = ThumbPending
	}
}

func upsertTx(tx *sql.Tx, doc IndexedDocument) error {
	if doc.Tags == nil {
		doc.Tags = []string{}
	}
	normalizeThumbStatus(&doc)
	tagsBytes, _ := json.Marshal(doc.Tags)
	tagsText := strings.Join(doc.Tags, " ")
	hasAtt := 0
	if doc.HasAttachments {
		hasAtt = 1
	}
	isPriv := 0
	if doc.IsPrivate {
		isPriv = 1
	}
	starred := 0
	if doc.Starred {
		starred = 1
	}

	if _, err := tx.Exec(`DELETE FROM notes_fts WHERE path = ?`, doc.Path); err != nil {
		return err
	}

	_, err := tx.Exec(`
INSERT INTO notes_meta (
	path, title, notebook, tags_json, tags_text, created, modified,
	excerpt, body_plain, thumbnail_asset, thumb_status, has_attachments, is_private, starred, etag, mtime_unix
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(path) DO UPDATE SET
	title = excluded.title,
	notebook = excluded.notebook,
	tags_json = excluded.tags_json,
	tags_text = excluded.tags_text,
	created = excluded.created,
	modified = excluded.modified,
	excerpt = excluded.excerpt,
	body_plain = excluded.body_plain,
	thumbnail_asset = excluded.thumbnail_asset,
	thumb_status = excluded.thumb_status,
	has_attachments = excluded.has_attachments,
	is_private = excluded.is_private,
	starred = excluded.starred,
	etag = excluded.etag,
	mtime_unix = excluded.mtime_unix
`,
		doc.Path, doc.Title, doc.Notebook, string(tagsBytes), tagsText,
		doc.Created, doc.Modified, doc.Excerpt, doc.PlainText,
		doc.ThumbnailAsset, doc.ThumbStatus, hasAtt, isPriv, starred, doc.ETag, doc.MTimeUnix,
	)
	if err != nil {
		return err
	}

	_, err = tx.Exec(
		`INSERT INTO notes_fts (path, title, tags_text, body) VALUES (?, ?, ?, ?)`,
		doc.Path, doc.Title, tagsText, doc.PlainText,
	)
	return err
}

// Delete 移除單篇筆記索引
func (s *Store) Delete(relPath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM notes_meta WHERE path = ?`, relPath); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM notes_fts WHERE path = ?`, relPath); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.maybeCheckpointLocked()
	return nil
}

// RenamePrefix 更新整個目錄重新命名後的筆記路徑
func (s *Store) DeleteByPrefix(prefix string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 跳脫 LIKE 萬用字元：資料夾名稱可能含底線或百分比，不能讓它們匹配到其他筆記本。
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix)
	like := escaped + `/%`
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM notes_fts WHERE path = ? OR path LIKE ? ESCAPE '\'`, prefix, like); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM notes_meta WHERE path = ? OR path LIKE ? ESCAPE '\'`, prefix, like); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.maybeCheckpointLocked()
	return nil
}

// List 依篩選與排序條件查詢筆記摘要清單
func (s *Store) List(f ListFilter) ([]IndexedDocument, int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var where []string
	var args []any

	if !f.IncludePrivate {
		where = append(where, "m.is_private = 0")
	}
	if f.Notebook != "" {
		where = append(where, "(m.notebook = ? OR m.notebook LIKE ?)")
		args = append(args, f.Notebook, f.Notebook+"/%")
	}
	if f.Tag != "" {
		where = append(where, `EXISTS (SELECT 1 FROM json_each(m.tags_json) WHERE LOWER(value) = LOWER(?))`)
		args = append(args, f.Tag)
	}
	if f.OnlyStarred {
		where = append(where, "m.starred = 1")
	}
	if strings.TrimSpace(f.Query) != "" {
		tokens := strings.Fields(strings.TrimSpace(f.Query))
		for _, tok := range tokens {
			like := "%" + tok + "%"
			where = append(where, "(m.title LIKE ? OR m.body_plain LIKE ? OR m.tags_text LIKE ?)")
			args = append(args, like, like, like)
		}
	}

	whereClause := ""
	if len(where) > 0 {
		whereClause = "WHERE " + strings.Join(where, " AND ")
	}

	var total int
	countSQL := "SELECT COUNT(*) FROM notes_meta m " + whereClause
	if err := s.db.QueryRow(countSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	sortCol := "m.modified"
	switch f.SortBy {
	case "created":
		sortCol = "m.created"
	case "title":
		sortCol = "m.title COLLATE NOCASE"
	}
	sortDir := "DESC"
	if strings.EqualFold(f.SortDir, "asc") {
		sortDir = "ASC"
	}

	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	querySQL := fmt.Sprintf(`
SELECT m.path, m.title, m.notebook, m.tags_json, m.created, m.modified,
       m.excerpt, m.thumbnail_asset, m.thumb_status, m.has_attachments, m.is_private, m.starred, m.etag, m.mtime_unix
FROM notes_meta m
%s
ORDER BY %s %s, m.path ASC
LIMIT ? OFFSET ?
`, whereClause, sortCol, sortDir)

	listArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.Query(querySQL, listArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []IndexedDocument
	for rows.Next() {
		var d IndexedDocument
		var tagsJSON string
		var hasAtt, isPriv, starred int
		if err := rows.Scan(
			&d.Path, &d.Title, &d.Notebook, &tagsJSON, &d.Created, &d.Modified,
			&d.Excerpt, &d.ThumbnailAsset, &d.ThumbStatus, &hasAtt, &isPriv, &starred, &d.ETag, &d.MTimeUnix,
		); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal([]byte(tagsJSON), &d.Tags)
		if d.Tags == nil {
			d.Tags = []string{}
		}
		d.HasAttachments = hasAtt == 1
		d.IsPrivate = isPriv == 1
		d.Starred = starred == 1
		normalizeThumbStatus(&d)
		out = append(out, d)
	}
	if out == nil {
		out = []IndexedDocument{}
	}
	return out, total, nil
}

// Search 執行全文檢索（>=3 字元走 FTS5 trigram BM25 + snippet；<3 短中文字元自動走 LIKE + 高亮）
func (s *Store) Search(query string, includePrivate bool, limit int) ([]SearchHit, error) {
	return s.SearchScoped(query, SearchScope{}, includePrivate, limit)
}

// SearchScoped 與 Search 相同，但只回傳落在 scope 內的命中。
// 分享閱讀必須使用此方法：範圍限制在 SQL 層完成，不會把範圍外內容送到呼叫端。
func (s *Store) SearchScoped(query string, scope SearchScope, includePrivate bool, limit int) ([]SearchHit, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	q := strings.TrimSpace(query)
	if q == "" {
		return []SearchHit{}, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}

	tokens := strings.Fields(q)
	canUseFTS := len(tokens) > 0
	for _, tok := range tokens {
		if utf8.RuneCountInString(tok) < 3 {
			canUseFTS = false
			break
		}
	}

	if canUseFTS {
		ftsExpr := buildTrigramMatchExpr(tokens)
		privClause := "AND m.is_private = 0"
		if includePrivate {
			privClause = ""
		}
		scopeClause, scopeArgs := scope.where("m")
		sqlStr := fmt.Sprintf(`
SELECT m.path, m.title, m.notebook, m.tags_json, m.modified, m.is_private,
       snippet(notes_fts, 3, '<mark>', '</mark>', '…', 28),
       m.body_plain
FROM notes_fts
JOIN notes_meta m ON m.path = notes_fts.path
WHERE notes_fts MATCH ? %s %s
ORDER BY bm25(notes_fts, 10.0, 5.0, 1.0)
LIMIT ?
`, privClause, scopeClause)

		args := append([]any{ftsExpr}, scopeArgs...)
		args = append(args, limit)
		rows, err := s.db.Query(sqlStr, args...)
		if err == nil {
			defer rows.Close()
			var hits []SearchHit
			for rows.Next() {
				var h SearchHit
				var tagsJSON, bodyPlain string
				var isPriv int
				if err := rows.Scan(&h.Path, &h.Title, &h.Notebook, &tagsJSON, &h.Modified, &isPriv, &h.Snippet, &bodyPlain); err != nil {
					return nil, err
				}
				_ = json.Unmarshal([]byte(tagsJSON), &h.Tags)
				if h.Tags == nil {
					h.Tags = []string{}
				}
				h.IsPrivate = isPriv == 1
				h.MatchCount = countTermOccurrences(bodyPlain, tokens)
				if strings.TrimSpace(h.Snippet) == "" {
					h.Snippet = highlightText(h.Title, tokens, 100)
				}
				hits = append(hits, h)
			}
			if hits != nil {
				return hits, nil
			}
		}
	}

	// 短關鍵字（如「保險」、「車票」、「C#」）走索引欄位與全文精準子字串搜尋並產生 <mark> 片段
	var conds []string
	var args []any
	if !includePrivate {
		conds = append(conds, "is_private = 0")
	}
	if scopeClause, scopeArgs := scope.where("notes_meta"); scopeClause != "" {
		conds = append(conds, strings.TrimPrefix(scopeClause, "AND "))
		args = append(args, scopeArgs...)
	}
	for _, tok := range tokens {
		like := "%" + tok + "%"
		conds = append(conds, "(title LIKE ? OR tags_text LIKE ? OR body_plain LIKE ?)")
		args = append(args, like, like, like)
	}
	args = append(args, tokens[0], "%"+tokens[0]+"%", limit)

	sqlFallback := fmt.Sprintf(`
SELECT path, title, notebook, tags_json, modified, is_private, body_plain
FROM notes_meta
WHERE %s
ORDER BY CASE WHEN LOWER(title) = LOWER(?) THEN 0 WHEN title LIKE ? THEN 1 ELSE 2 END, modified DESC
LIMIT ?
`, strings.Join(conds, " AND "))

	rows, err := s.db.Query(sqlFallback, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	hits := []SearchHit{}
	for rows.Next() {
		var h SearchHit
		var tagsJSON, bodyPlain string
		var isPriv int
		if err := rows.Scan(&h.Path, &h.Title, &h.Notebook, &tagsJSON, &h.Modified, &isPriv, &bodyPlain); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(tagsJSON), &h.Tags)
		if h.Tags == nil {
			h.Tags = []string{}
		}
		h.IsPrivate = isPriv == 1
		h.MatchCount = countTermOccurrences(bodyPlain, tokens)
		h.Snippet = highlightText(bodyPlain, tokens, 110)
		hits = append(hits, h)
	}
	return hits, nil
}

// CountPrivateMatches 統計尚未解鎖時被隱藏的私密筆記命中數，不回傳內容
func (s *Store) CountPrivateMatches(query string) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	tokens := strings.Fields(strings.TrimSpace(query))
	if len(tokens) == 0 {
		return 0, nil
	}
	conds := []string{"is_private = 1"}
	args := make([]any, 0, len(tokens)*3)
	for _, tok := range tokens {
		like := "%" + tok + "%"
		conds = append(conds, "(title LIKE ? OR tags_text LIKE ? OR body_plain LIKE ?)")
		args = append(args, like, like, like)
	}
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM notes_meta WHERE `+strings.Join(conds, " AND "), args...).Scan(&n)
	return n, err
}

// ListTags 統計所有標籤與對應筆記數
func (s *Store) ListTags(includePrivate bool) ([]TagCount, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	privWhere := "WHERE m.is_private = 0"
	if includePrivate {
		privWhere = ""
	}
	rows, err := s.db.Query(fmt.Sprintf(`
SELECT j.value AS tag_name, COUNT(*) AS cnt
FROM notes_meta m, json_each(m.tags_json) j
%s
GROUP BY j.value
ORDER BY cnt DESC, tag_name COLLATE NOCASE ASC
`, privWhere))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []TagCount{}
	for rows.Next() {
		var tc TagCount
		if err := rows.Scan(&tc.Name, &tc.Count); err != nil {
			return nil, err
		}
		out = append(out, tc)
	}
	return out, nil
}

// NotebookCounts 回傳每個筆記本直屬的筆記數與是否私密
func (s *Store) NotebookCounts(includePrivate bool) (map[string]int, int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	privWhere := "WHERE is_private = 0"
	if includePrivate {
		privWhere = ""
	}
	rows, err := s.db.Query(fmt.Sprintf(`SELECT notebook, COUNT(*) FROM notes_meta %s GROUP BY notebook`, privWhere))
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	counts := make(map[string]int)
	total := 0
	for rows.Next() {
		var nb string
		var cnt int
		if err := rows.Scan(&nb, &cnt); err != nil {
			return nil, 0, err
		}
		counts[nb] = cnt
		total += cnt
	}
	return counts, total, nil
}

// StarredCount 回傳加星筆記數（可視私密解鎖狀態）。
func (s *Store) StarredCount(includePrivate bool) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	sqlStr := `SELECT COUNT(*) FROM notes_meta WHERE starred = 1`
	if !includePrivate {
		sqlStr += ` AND is_private = 0`
	}
	var n int
	if err := s.db.QueryRow(sqlStr).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// DocStamp 用於增量索引比對。
type DocStamp struct {
	Path      string
	ETag      string
	MTimeUnix int64
}

// GetMeta 讀取單篇索引摘要（含縮圖狀態）；找不到時 ok=false。
func (s *Store) GetMeta(relPath string) (IndexedDocument, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var d IndexedDocument
	var tagsJSON string
	var hasAtt, isPriv, starred int
	err := s.db.QueryRow(`
SELECT path, title, notebook, tags_json, created, modified,
       excerpt, thumbnail_asset, thumb_status, has_attachments, is_private, starred, etag, mtime_unix
FROM notes_meta WHERE path = ?
`, relPath).Scan(
		&d.Path, &d.Title, &d.Notebook, &tagsJSON, &d.Created, &d.Modified,
		&d.Excerpt, &d.ThumbnailAsset, &d.ThumbStatus, &hasAtt, &isPriv, &starred, &d.ETag, &d.MTimeUnix,
	)
	if err == sql.ErrNoRows {
		return IndexedDocument{}, false, nil
	}
	if err != nil {
		return IndexedDocument{}, false, err
	}
	_ = json.Unmarshal([]byte(tagsJSON), &d.Tags)
	if d.Tags == nil {
		d.Tags = []string{}
	}
	d.HasAttachments = hasAtt == 1
	d.IsPrivate = isPriv == 1
	d.Starred = starred == 1
	normalizeThumbStatus(&d)
	return d, true, nil
}

// SetThumbStatus 只更新縮圖狀態（產圖完成／標無圖時用，不碰正文索引）。
func (s *Store) SetThumbStatus(relPath, status string) error {
	switch status {
	case ThumbPending, ThumbReady, ThumbNone:
	default:
		return fmt.Errorf("invalid thumb_status: %q", status)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE notes_meta SET thumb_status = ? WHERE path = ?`, status, relPath)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	s.maybeCheckpointLocked()
	return nil
}

// AllStamps 回傳索引中所有筆記的 path、etag 與 mtime_unix，供增量重建比對使用。
func (s *Store) AllStamps() (map[string]DocStamp, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.Query(`SELECT path, etag, mtime_unix FROM notes_meta`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]DocStamp)
	for rows.Next() {
		var st DocStamp
		if err := rows.Scan(&st.Path, &st.ETag, &st.MTimeUnix); err != nil {
			return nil, err
		}
		out[st.Path] = st
	}
	return out, rows.Err()
}

func buildTrigramMatchExpr(tokens []string) string {
	quoted := make([]string, 0, len(tokens))
	for _, t := range tokens {
		escaped := strings.ReplaceAll(t, `"`, `""`)
		quoted = append(quoted, `"`+escaped+`"`)
	}
	return strings.Join(quoted, " AND ")
}

func highlightText(body string, tokens []string, windowRunes int) string {
	if body == "" {
		return ""
	}
	lowerBody := strings.ToLower(body)
	firstByteIdx := -1
	for _, tok := range tokens {
		idx := strings.Index(lowerBody, strings.ToLower(tok))
		if idx >= 0 && (firstByteIdx == -1 || idx < firstByteIdx) {
			firstByteIdx = idx
		}
	}

	runes := []rune(body)
	startRune := 0
	if firstByteIdx > 0 {
		runePos := utf8.RuneCountInString(body[:firstByteIdx])
		if runePos > 24 {
			startRune = runePos - 24
		}
	}
	endRune := startRune + windowRunes
	if endRune > len(runes) {
		endRune = len(runes)
	}

	slice := string(runes[startRune:endRune])
	escaped := htmlEscapeMinimal(slice)
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		escaped = markCaseInsensitive(escaped, htmlEscapeMinimal(tok))
	}
	prefix := ""
	if startRune > 0 {
		prefix = "…"
	}
	suffix := ""
	if endRune < len(runes) {
		suffix = "…"
	}
	return prefix + escaped + suffix
}

func htmlEscapeMinimal(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}

func markCaseInsensitive(text, needle string) string {
	if needle == "" {
		return text
	}
	lowerText := strings.ToLower(text)
	lowerNeedle := strings.ToLower(needle)
	var out strings.Builder
	idx := 0
	for {
		pos := strings.Index(lowerText[idx:], lowerNeedle)
		if pos == -1 {
			out.WriteString(text[idx:])
			break
		}
		abs := idx + pos
		out.WriteString(text[idx:abs])
		out.WriteString("<mark>")
		out.WriteString(text[abs : abs+len(needle)])
		out.WriteString("</mark>")
		idx = abs + len(needle)
	}
	return out.String()
}
