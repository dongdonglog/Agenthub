package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// WebsiteTask 是一次官网受控发布（或恢复）任务的受理记录。
type WebsiteTask struct {
	ID                  string            `json:"id"`
	Site                string            `json:"site"`
	Operation           string            `json:"operation"`
	ChatID              string            `json:"chat_id"`
	SenderOpenID        string            `json:"sender_open_id"`
	CommandMessageID    string            `json:"command_message_id"`
	AttachmentMessageID string            `json:"attachment_message_id"`
	AttachmentIndex     int               `json:"attachment_index"`
	ExpectedSHA256      string            `json:"expected_sha256"`
	State               string            `json:"state"`
	CommitSHA           string            `json:"commit_sha"`
	BuildNumber         int               `json:"build_number"`
	Detail              string            `json:"detail"`
	Manifest            map[string]string `json:"manifest"`
	CreatedAt           time.Time         `json:"created_at"`
	UpdatedAt           time.Time         `json:"updated_at"`
}

// WebsiteStore 读写官网发布任务。
type WebsiteStore struct{ pool *pgxpool.Pool }

// NewWebsiteStore 构造任务存储。
func NewWebsiteStore(db *DB) *WebsiteStore {
	if db == nil {
		return nil
	}
	return &WebsiteStore{pool: db.Pool()}
}

// CreateWebsiteTask 幂等创建任务；重复时返回已存在任务。
func (s *WebsiteStore) CreateWebsiteTask(ctx context.Context, t *WebsiteTask) (*WebsiteTask, bool, error) {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO website_release_task
			(id, site, operation, chat_id, sender_open_id, command_message_id,
			 attachment_message_id, attachment_index, expected_sha256, state, detail)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (site, command_message_id, operation) DO NOTHING`,
		t.ID, t.Site, t.Operation, t.ChatID, t.SenderOpenID, t.CommandMessageID,
		t.AttachmentMessageID, t.AttachmentIndex, t.ExpectedSHA256, t.State, t.Detail)
	if err != nil {
		return nil, false, err
	}
	existing, err := s.FindWebsiteTask(ctx, t.Site, t.CommandMessageID, t.Operation)
	if err != nil {
		return nil, false, err
	}
	return existing, tag.RowsAffected() == 0, nil
}

// FindWebsiteTask 按命令消息与操作查任务。
func (s *WebsiteStore) FindWebsiteTask(ctx context.Context, site, commandMessageID, operation string) (*WebsiteTask, error) {
	var t WebsiteTask
	err := s.pool.QueryRow(ctx, `
		SELECT id, site, operation, chat_id, sender_open_id, command_message_id,
		       attachment_message_id, attachment_index, expected_sha256, state,
		       commit_sha, build_number, detail, manifest, created_at, updated_at
		FROM website_release_task
		WHERE site = $1 AND command_message_id = $2 AND operation = $3`,
		site, commandMessageID, operation).Scan(
		&t.ID, &t.Site, &t.Operation, &t.ChatID, &t.SenderOpenID, &t.CommandMessageID,
		&t.AttachmentMessageID, &t.AttachmentIndex, &t.ExpectedSHA256, &t.State,
		&t.CommitSHA, &t.BuildNumber, &t.Detail, &t.Manifest, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// GetWebsiteTask 按 ID 查任务。
func (s *WebsiteStore) GetWebsiteTask(ctx context.Context, id string) (*WebsiteTask, error) {
	var t WebsiteTask
	err := s.pool.QueryRow(ctx, `
		SELECT id, site, operation, chat_id, sender_open_id, command_message_id,
		       attachment_message_id, attachment_index, expected_sha256, state,
		       commit_sha, build_number, detail, manifest, created_at, updated_at
		FROM website_release_task WHERE id = $1`, id).Scan(
		&t.ID, &t.Site, &t.Operation, &t.ChatID, &t.SenderOpenID, &t.CommandMessageID,
		&t.AttachmentMessageID, &t.AttachmentIndex, &t.ExpectedSHA256, &t.State,
		&t.CommitSHA, &t.BuildNumber, &t.Detail, &t.Manifest, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// UpdateWebsiteTask 更新任务状态、提交、构建号与说明。
func (s *WebsiteStore) UpdateWebsiteTask(ctx context.Context, id, state, commit string, build int, detail string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE website_release_task
		SET state = $2, commit_sha = CASE WHEN $3 <> '' THEN $3 ELSE commit_sha END,
		    build_number = CASE WHEN $4 > 0 THEN $4 ELSE build_number END,
		    detail = $5, updated_at = now()
		WHERE id = $1`, id, state, commit, build, detail)
	return err
}

// ActiveWebsiteTask 返回站点上仍在进行中的任务（站点锁）。
//
// @remarks 只把「已受理但未终态」的任务视为占用；终态失败/成功不阻塞下一次发布。
func (s *WebsiteStore) ActiveWebsiteTask(ctx context.Context, site string, staleAfter time.Duration) (*WebsiteTask, error) {
	var t WebsiteTask
	err := s.pool.QueryRow(ctx, `
		SELECT id, site, operation, chat_id, sender_open_id, command_message_id,
		       attachment_message_id, attachment_index, expected_sha256, state,
		       commit_sha, build_number, detail, manifest, created_at, updated_at
		FROM website_release_task
		WHERE site = $1
		  AND state IN ('accepted','checking','publishing','building','confirming')
		  AND updated_at > now() - make_interval(secs => $2)
		ORDER BY created_at DESC LIMIT 1`, site, staleAfter.Seconds()).Scan(
		&t.ID, &t.Site, &t.Operation, &t.ChatID, &t.SenderOpenID, &t.CommandMessageID,
		&t.AttachmentMessageID, &t.AttachmentIndex, &t.ExpectedSHA256, &t.State,
		&t.CommitSHA, &t.BuildNumber, &t.Detail, &t.Manifest, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// SaveWebsiteManifest 保存已核验的逐文件清单，供线上核对使用。
func (s *WebsiteStore) SaveWebsiteManifest(ctx context.Context, id string, manifest map[string]string) error {
	raw, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `UPDATE website_release_task SET manifest = $2, updated_at = now() WHERE id = $1`, id, raw)
	return err
}

// MessageByExternalID 按外部消息 ID 取可信的消息上下文（群、发送者、正文）。
func (s *WebsiteStore) MessageByExternalID(ctx context.Context, externalID string) (chatID, sender, text, conversationID string, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT chat_id, sender, text, conversation_id
		FROM message_state
		WHERE external_id = $1 AND role = 'user'
		ORDER BY created_at DESC LIMIT 1`, externalID).Scan(&chatID, &sender, &text, &conversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", "", false, nil
	}
	if err != nil {
		return "", "", "", "", false, err
	}
	return chatID, sender, text, conversationID, true, nil
}
