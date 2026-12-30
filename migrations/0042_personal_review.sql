-- No backfill. Only opted-in, authenticated private text inputs get an owner.
ALTER TABLE message_state ADD COLUMN review_owner text NOT NULL DEFAULT '';
CREATE INDEX review_inputs ON message_state(review_owner, created_at) WHERE review_owner <> '';
CREATE INDEX review_runs ON run_state ((input_ids->>0)) WHERE state = 'completed';

CREATE TABLE learning_user (
    owner text PRIMARY KEY,
    scope text NOT NULL,
    sender text NOT NULL,
    chat_id text NOT NULL,
    enabled boolean NOT NULL DEFAULT false,
    since timestamptz NOT NULL DEFAULT now(),
    paused boolean NOT NULL DEFAULT false,
    weekday smallint NOT NULL DEFAULT 5 CHECK (weekday BETWEEN 0 AND 6),
    minute smallint NOT NULL DEFAULT 1020 CHECK (minute BETWEEN 0 AND 1439),
    bind_hash text UNIQUE,
    bind_until timestamptz,
    session_hash text UNIQUE,
    session_until timestamptz
);

-- The job is also the deduplication record. Deletion keeps only a tombstone.
CREATE TABLE learning_note (
    id bigserial PRIMARY KEY,
    owner text NOT NULL REFERENCES learning_user(owner) ON DELETE CASCADE,
    run_id text NOT NULL UNIQUE,
    state text NOT NULL CHECK (state IN ('processing','failed','skipped','ready','deleted')),
    attempts int NOT NULL DEFAULT 1,
    claimed_at timestamptz NOT NULL DEFAULT now(),
    lesson jsonb,
    revisions jsonb NOT NULL DEFAULT '[]',
    version int NOT NULL DEFAULT 1,
    favorite boolean NOT NULL DEFAULT false,
    practice text NOT NULL DEFAULT 'new' CHECK (practice IN ('new','later','mastered','muted')),
    changed_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX learning_recent ON learning_note(owner,changed_at DESC) WHERE state='ready';
CREATE INDEX learning_budget ON learning_note(owner,claimed_at);

-- Revalidate every member of the source batch on reads as well as extraction.
CREATE VIEW learning_source AS
SELECT r.id AS run_id, m.review_owner AS owner, r.conversation_id, r.ended_at,
       m.created_at, r.input_ids, r.output
FROM message_state m
JOIN run_state r ON r.input_ids->>0=m.id
JOIN learning_user u ON u.owner=m.review_owner
WHERE m.review_owner<>'' AND r.state='completed' AND r.ended_at IS NOT NULL
  AND r.chat_id=u.chat_id AND r.output<>''
  AND NOT EXISTS (
      SELECT 1 FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(r.input_ids)='array'
          THEN r.input_ids ELSE '[]'::jsonb END) i
      LEFT JOIN message_state x ON x.id=i.value
      WHERE x.id IS NULL OR x.review_owner<>u.owner OR x.sender<>u.sender
        OR x.chat_id<>u.chat_id OR x.conversation_id<>r.conversation_id OR x.generation<>m.generation
        OR x.role<>'user' OR x.chat_kind<>'p2p' OR x.msg_type<>'text' OR x.status<>'done'
        OR x.sent_by_admin OR x.no_reply OR x.case_id<>''
  );
