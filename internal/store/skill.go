package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SkillStore 提供技能更新所需的可信消息上下文与审计写入。
type SkillStore struct{ pool *pgxpool.Pool }

// NewSkillStore 构造技能存储。
func NewSkillStore(db *DB) *SkillStore { return &SkillStore{pool: db.Pool()} }

// MessageByExternalID 按通道原始消息 ID 取可信的群、发送者与正文。
//
// @remarks 用于技能更新授权：只认平台事件落库的发送者与群，不认模型转述。
func (s *SkillStore) MessageByExternalID(ctx context.Context, externalID string) (chatID, sender, text string, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT chat_id, sender, text
		FROM message_state
		WHERE external_id = $1 AND role = 'user'
		ORDER BY created_at DESC LIMIT 1`, externalID).Scan(&chatID, &sender, &text)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", false, nil
	}
	if err != nil {
		return "", "", "", false, err
	}
	return chatID, sender, text, true, nil
}

// Audit 写入管理台可见的审计记录。actor/action/target/detail 由调用方保证不含敏感内容。
func (s *SkillStore) Audit(ctx context.Context, actor, action, target, detail string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO audit_log (actor, action, target, detail) VALUES ($1,$2,$3,$4)`, actor, action, target, detail)
	return err
}
