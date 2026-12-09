-- 会话类型随消息持久化。
--
-- 此前 ChatKind 只存在于内存：重启后 SessionInfos 拿不到 group/p2p，
-- 一律退化成 unknown，再因为展示名为空被判成「内部会话」而从管理台隐藏。
-- 用户侧表现就是「我明明在私聊，页面上看不到这个人」。
ALTER TABLE message_state ADD COLUMN IF NOT EXISTS chat_kind text NOT NULL DEFAULT '';

-- 回填：cron 会话是内部任务，其余按群聊处理（无法还原 p2p/group 时，
-- 至少不要继续当作内部会话隐藏）。真正的类型会在下一条消息到来时写准。
UPDATE message_state SET chat_kind = 'scheduled' WHERE conversation_id LIKE 'cron:%' AND chat_kind = '';
