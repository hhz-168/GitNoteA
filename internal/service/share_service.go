package service

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/pkg/ftsindex"
)

var (
	ErrShareNotFound     = errors.New("找不到此分享或已撤銷")
	ErrShareForbidden    = errors.New("沒有權限存取此分享")
	ErrSharePrivatePath  = errors.New("私密區 (_private) 內容不可分享")
	ErrShareInvalid      = errors.New("分享參數不合法")
	ErrShareLocalLimited = errors.New("本機模式僅支援公開連結分享")
	ErrShareOutOfScope   = errors.New("路徑超出分享範圍")
	ErrShareWriteDenied  = errors.New("分享內容唯讀，禁止寫入")
)

type ShareService struct {
	db             *appdb.DB
	authEnabled    bool
	privatePrefix  string
	privateEnabled bool
}

func NewShareService(db *appdb.DB, authEnabled, privateEnabled bool, privatePrefix string) *ShareService {
	return &ShareService{
		db:             db,
		authEnabled:    authEnabled,
		privateEnabled: privateEnabled,
		privatePrefix:  privatePrefix,
	}
}

func (s *ShareService) CrossUserSharingEnabled() bool {
	return s.authEnabled
}

func normalizeSharePath(p string) string {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	s = strings.TrimPrefix(s, "/")
	s = path.Clean(s)
	if s == "." || s == ".." || strings.HasPrefix(s, "../") || strings.Contains(s, "..") {
		return ""
	}
	return s
}

func (s *ShareService) isPrivatePath(rel string) bool {
	if !s.privateEnabled || s.privatePrefix == "" {
		return false
	}
	cleaned := strings.Trim(rel, "/")
	prefix := strings.Trim(strings.ReplaceAll(s.privatePrefix, "\\", "/"), "/")
	return strings.EqualFold(cleaned, prefix) || strings.HasPrefix(strings.ToLower(cleaned), strings.ToLower(prefix)+"/")
}

// PathInShareScope 檢查 requestPath 是否在分享目標範圍內（目錄遞迴）。
func PathInShareScope(targetType, targetPath, requestPath string) bool {
	target := normalizeSharePath(targetPath)
	req := normalizeSharePath(requestPath)
	if target == "" || req == "" {
		return false
	}
	switch targetType {
	case "note":
		return strings.EqualFold(req, target)
	case "notebook":
		return strings.EqualFold(req, target) || strings.HasPrefix(strings.ToLower(req), strings.ToLower(target)+"/")
	default:
		return false
	}
}

func (s *ShareService) CreateShare(ownerUserID, workspaceID string, req model.CreateShareRequest) (model.ShareInfo, string, error) {
	if s.db == nil {
		return model.ShareInfo{}, "", ErrShareInvalid
	}
	targetType := strings.TrimSpace(req.TargetType)
	targetPath := normalizeSharePath(req.TargetPath)
	access := strings.TrimSpace(req.Access)
	if targetPath == "" || (targetType != "note" && targetType != "notebook") {
		return model.ShareInfo{}, "", ErrShareInvalid
	}
	if access != "public" && access != "users" && access != "groups" {
		return model.ShareInfo{}, "", ErrShareInvalid
	}
	if s.isPrivatePath(targetPath) {
		return model.ShareInfo{}, "", ErrSharePrivatePath
	}
	if !s.CrossUserSharingEnabled() && access != "public" {
		return model.ShareInfo{}, "", ErrShareLocalLimited
	}

	var tokenPlain string
	var tokenHash string
	var principals []appdb.SharePrincipal

	switch access {
	case "public":
		tok, err := appdb.NewShareToken()
		if err != nil {
			return model.ShareInfo{}, "", err
		}
		tokenPlain = tok
		tokenHash = appdb.HashShareToken(tok)
	case "users":
		if len(req.UserIDs) == 0 && len(req.Logins) == 0 {
			return model.ShareInfo{}, "", fmt.Errorf("%w：請指定至少一個帳號", ErrShareInvalid)
		}
		seen := map[string]struct{}{}
		for _, uid := range req.UserIDs {
			uid = strings.TrimSpace(uid)
			if uid == "" {
				continue
			}
			if _, err := s.db.GetUserByID(uid); err != nil {
				return model.ShareInfo{}, "", fmt.Errorf("%w：用戶不存在 %s", ErrShareInvalid, uid)
			}
			if _, ok := seen[uid]; ok {
				continue
			}
			seen[uid] = struct{}{}
			principals = append(principals, appdb.SharePrincipal{PrincipalType: "user", PrincipalID: uid})
		}
		for _, login := range req.Logins {
			uid, err := s.db.FindUserIDByLogin(login)
			if err != nil {
				return model.ShareInfo{}, "", fmt.Errorf("%w：找不到帳號 %s", ErrShareInvalid, login)
			}
			if _, ok := seen[uid]; ok {
				continue
			}
			seen[uid] = struct{}{}
			principals = append(principals, appdb.SharePrincipal{PrincipalType: "user", PrincipalID: uid})
		}
		if len(principals) == 0 {
			return model.ShareInfo{}, "", fmt.Errorf("%w：請指定至少一個帳號", ErrShareInvalid)
		}
	case "groups":
		if len(req.GroupIDs) == 0 {
			return model.ShareInfo{}, "", fmt.Errorf("%w：請指定至少一個群組", ErrShareInvalid)
		}
		seen := map[string]struct{}{}
		for _, gid := range req.GroupIDs {
			gid = strings.TrimSpace(gid)
			if gid == "" {
				continue
			}
			if _, err := s.db.GetShareGroup(gid); err != nil {
				return model.ShareInfo{}, "", fmt.Errorf("%w：群組不存在", ErrShareInvalid)
			}
			if _, ok := seen[gid]; ok {
				continue
			}
			seen[gid] = struct{}{}
			principals = append(principals, appdb.SharePrincipal{PrincipalType: "group", PrincipalID: gid})
		}
		if len(principals) == 0 {
			return model.ShareInfo{}, "", fmt.Errorf("%w：請指定至少一個群組", ErrShareInvalid)
		}
	}

	rec, err := s.db.CreateShare(appdb.CreateShareParams{
		OwnerUserID: ownerUserID,
		WorkspaceID: workspaceID,
		TargetType:  targetType,
		TargetPath:  targetPath,
		Access:      access,
		TokenHash:   tokenHash,
		Principals:  principals,
	})
	if err != nil {
		return model.ShareInfo{}, "", err
	}
	_ = s.db.InsertShareAudit(rec.ID, "create", ownerUserID, access+":"+targetType+":"+targetPath)
	info, err := s.toShareInfo(rec, true)
	if err != nil {
		return model.ShareInfo{}, "", err
	}
	return info, tokenPlain, nil
}

func (s *ShareService) RevokeShare(ownerUserID, shareID string) error {
	if err := s.db.RevokeShare(shareID, ownerUserID); err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			return ErrShareNotFound
		}
		return err
	}
	_ = s.db.InsertShareAudit(shareID, "revoke", ownerUserID, "")
	return nil
}

// RegeneratePublicToken 為既有公開分享重新產生連結（明文只在本次回傳一次）。
// 用途：公開連結的明文不落庫，遺失後原本只能撤銷重建；此方法可原地換發新連結。
func (s *ShareService) RegeneratePublicToken(ownerUserID, shareID string) (string, model.ShareInfo, error) {
	if s.db == nil {
		return "", model.ShareInfo{}, ErrShareInvalid
	}
	rec, err := s.db.GetShareByID(strings.TrimSpace(shareID))
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			return "", model.ShareInfo{}, ErrShareNotFound
		}
		return "", model.ShareInfo{}, err
	}
	if rec.OwnerUserID != ownerUserID {
		return "", model.ShareInfo{}, ErrShareForbidden
	}
	if rec.RevokedAt != "" {
		return "", model.ShareInfo{}, ErrShareNotFound
	}
	if rec.Access != "public" {
		return "", model.ShareInfo{}, fmt.Errorf("%w：只有公開連結分享可以重新產生連結", ErrShareInvalid)
	}
	tok, err := appdb.NewShareToken()
	if err != nil {
		return "", model.ShareInfo{}, err
	}
	updated, err := s.db.UpdateShareTokenHash(rec.ID, ownerUserID, appdb.HashShareToken(tok))
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			return "", model.ShareInfo{}, ErrShareNotFound
		}
		return "", model.ShareInfo{}, err
	}
	_ = s.db.InsertShareAudit(rec.ID, "regenerate-token", ownerUserID, "")
	info, err := s.toShareInfo(updated, true)
	if err != nil {
		return "", model.ShareInfo{}, err
	}
	return tok, info, nil
}

func (s *ShareService) ListOwnedShares(ownerUserID string) ([]model.ShareInfo, error) {
	recs, err := s.db.ListSharesByOwner(ownerUserID)
	if err != nil {
		return nil, err
	}
	out := make([]model.ShareInfo, 0, len(recs))
	for _, r := range recs {
		info, err := s.toShareInfo(r, true)
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, nil
}

func (s *ShareService) ListReceivedShares(userID string) ([]model.ShareInfo, error) {
	recs, err := s.db.ListSharesAccessibleByUser(userID)
	if err != nil {
		return nil, err
	}
	out := make([]model.ShareInfo, 0, len(recs))
	for _, r := range recs {
		info, err := s.toShareInfo(r, false)
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, nil
}

// ResolvePublicShare 以明文 token 解析未撤銷的公開分享。
func (s *ShareService) ResolvePublicShare(token string) (appdb.ShareRecord, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return appdb.ShareRecord{}, ErrShareNotFound
	}
	rec, err := s.db.GetShareByTokenHash(appdb.HashShareToken(token))
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			return appdb.ShareRecord{}, ErrShareNotFound
		}
		return appdb.ShareRecord{}, err
	}
	if rec.RevokedAt != "" {
		return appdb.ShareRecord{}, ErrShareNotFound
	}
	return rec, nil
}

// AuthorizeShareAccess 驗證呼叫者可否讀取此分享（公開 token 或登入用戶／群組）。
func (s *ShareService) AuthorizeShareAccess(shareID, viewerUserID, publicToken string) (appdb.ShareRecord, error) {
	rec, err := s.db.GetShareByID(shareID)
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			return appdb.ShareRecord{}, ErrShareNotFound
		}
		return appdb.ShareRecord{}, err
	}
	if rec.RevokedAt != "" {
		return appdb.ShareRecord{}, ErrShareNotFound
	}
	// 擁有者永遠可讀自己的分享
	if viewerUserID != "" && viewerUserID == rec.OwnerUserID {
		return rec, nil
	}
	switch rec.Access {
	case "public":
		if publicToken == "" {
			return appdb.ShareRecord{}, ErrShareForbidden
		}
		if appdb.HashShareToken(publicToken) != rec.TokenHash {
			return appdb.ShareRecord{}, ErrShareForbidden
		}
		return rec, nil
	case "users", "groups":
		if viewerUserID == "" || viewerUserID == "local" {
			return appdb.ShareRecord{}, ErrShareForbidden
		}
		ok, err := s.userIsPrincipal(rec, viewerUserID)
		if err != nil {
			return appdb.ShareRecord{}, err
		}
		if !ok {
			return appdb.ShareRecord{}, ErrShareForbidden
		}
		return rec, nil
	default:
		return appdb.ShareRecord{}, ErrShareForbidden
	}
}

func (s *ShareService) userIsPrincipal(rec appdb.ShareRecord, userID string) (bool, error) {
	principals, err := s.db.ListSharePrincipals(rec.ID)
	if err != nil {
		return false, err
	}
	for _, p := range principals {
		switch p.PrincipalType {
		case "user":
			if p.PrincipalID == userID {
				return true, nil
			}
		case "group":
			ok, err := s.db.UserInShareGroup(p.PrincipalID, userID)
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
		}
	}
	return false, nil
}

func (s *ShareService) EnsurePathInScope(rec appdb.ShareRecord, requestPath string) error {
	if !PathInShareScope(rec.TargetType, rec.TargetPath, requestPath) {
		return ErrShareOutOfScope
	}
	if s.isPrivatePath(requestPath) {
		return ErrShareOutOfScope
	}
	return nil
}

// NotebookFilterForShare 回傳 ListNotes 可用的 notebook 前綴；單筆記分享回傳特殊標記。
func NotebookFilterForShare(rec appdb.ShareRecord) (notebookFilter string, exactNotePath string) {
	switch rec.TargetType {
	case "note":
		return "", rec.TargetPath
	case "notebook":
		return rec.TargetPath, ""
	default:
		return "", ""
	}
}

// SearchScopeForShare 回傳此分享允許搜尋的路徑範圍。
// 第二個回傳值為 false 表示無法判定範圍，呼叫端必須視為「不可搜尋」（避免退化成整庫搜尋）。
func SearchScopeForShare(rec appdb.ShareRecord) (ftsindex.SearchScope, bool) {
	target := normalizeSharePath(rec.TargetPath)
	if target == "" {
		return ftsindex.SearchScope{}, false
	}
	switch rec.TargetType {
	case "note":
		return ftsindex.SearchScope{ExactPath: target}, true
	case "notebook":
		return ftsindex.SearchScope{PathPrefix: target}, true
	default:
		return ftsindex.SearchScope{}, false
	}
}

func (s *ShareService) toShareInfo(rec appdb.ShareRecord, includePrincipals bool) (model.ShareInfo, error) {
	info := model.ShareInfo{
		ID:          rec.ID,
		OwnerUserID: rec.OwnerUserID,
		WorkspaceID: rec.WorkspaceID,
		TargetType:  rec.TargetType,
		TargetPath:  rec.TargetPath,
		Access:      rec.Access,
		Revoked:     rec.RevokedAt != "",
		CreatedAt:   rec.CreatedAt,
		UpdatedAt:   rec.UpdatedAt,
		HasToken:    rec.Access == "public" && rec.TokenHash != "" && rec.RevokedAt == "",
	}
	if includePrincipals {
		principals, err := s.db.ListSharePrincipals(rec.ID)
		if err != nil {
			return model.ShareInfo{}, err
		}
		for _, p := range principals {
			switch p.PrincipalType {
			case "user":
				info.UserIDs = append(info.UserIDs, p.PrincipalID)
				if conn, err := s.db.GetConnectionByUserID(p.PrincipalID); err == nil {
					info.Logins = append(info.Logins, conn.Login)
				}
			case "group":
				info.GroupIDs = append(info.GroupIDs, p.PrincipalID)
			}
		}
	}
	return info, nil
}

func (s *ShareService) GetShareInfo(shareID string, asOwner bool) (model.ShareInfo, error) {
	rec, err := s.db.GetShareByID(shareID)
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			return model.ShareInfo{}, ErrShareNotFound
		}
		return model.ShareInfo{}, err
	}
	return s.toShareInfo(rec, asOwner)
}

func (s *ShareService) AuditAccess(shareID, actorUserID, detail string) {
	if s.db == nil {
		return
	}
	_ = s.db.InsertShareAudit(shareID, "access", actorUserID, detail)
}

// EnsureShareAliveForPath 確認分享未撤銷且筆記路徑在範圍內（供 OnlyOffice download/ref）。
func (s *ShareService) EnsureShareAliveForPath(shareID, notePath string) error {
	rec, err := s.db.GetShareByID(shareID)
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			return ErrShareNotFound
		}
		return err
	}
	if rec.RevokedAt != "" {
		return ErrShareNotFound
	}
	return s.EnsurePathInScope(rec, notePath)
}
