-- 官网受控发布任务：受理记录、幂等键、站点锁与发布证据。
CREATE TABLE IF NOT EXISTS website_release_task (
    id                    text PRIMARY KEY,
    site                  text NOT NULL DEFAULT 'mindaxi',
    operation             text NOT NULL,
    chat_id               text NOT NULL,
    sender_open_id        text NOT NULL,
    command_message_id    text NOT NULL,
    attachment_message_id text NOT NULL DEFAULT '',
    attachment_index      integer NOT NULL DEFAULT 0,
    expected_sha256       text NOT NULL DEFAULT '',
    state                 text NOT NULL DEFAULT 'accepted',
    commit_sha            text NOT NULL DEFAULT '',
    build_number          integer NOT NULL DEFAULT 0,
    detail                text NOT NULL DEFAULT '',
    manifest              jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now()
);

-- 以租户/命令消息/操作类型去重：重复投递返回原任务，不重复发布。
CREATE UNIQUE INDEX IF NOT EXISTS website_release_task_idem
    ON website_release_task (site, command_message_id, operation);
CREATE INDEX IF NOT EXISTS website_release_task_active
    ON website_release_task (site, state, created_at DESC);

-- 站点锁：同一站点同一时刻最多一个进行中的任务。
CREATE UNIQUE INDEX IF NOT EXISTS website_release_task_lock
    ON website_release_task (site)
    WHERE state IN ('accepted','checking','publishing','building','confirming');
