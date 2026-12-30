-- One private projection per owner. The source notes remain independent.
ALTER TABLE learning_user
    ADD COLUMN synthesis jsonb,
    ADD COLUMN synthesis_due timestamptz,
    ADD COLUMN synthesis_epoch bigint NOT NULL DEFAULT 0,
    ADD COLUMN synthesis_attempts int NOT NULL DEFAULT 0;

CREATE INDEX learning_synthesis_pending ON learning_user(scope,synthesis_due)
    WHERE enabled AND synthesis_due IS NOT NULL;

CREATE FUNCTION invalidate_learning_synthesis() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE learning_user SET synthesis=NULL, synthesis_epoch=synthesis_epoch+1,
        synthesis_attempts=0, synthesis_due=now()+interval '45 seconds'
    WHERE owner=COALESCE(NEW.owner, OLD.owner);
    RETURN NULL;
END $$;

CREATE TRIGGER learning_synthesis_changed
AFTER INSERT OR UPDATE OR DELETE ON learning_note
FOR EACH ROW EXECUTE FUNCTION invalidate_learning_synthesis();

UPDATE learning_user u SET synthesis_due=now()+interval '45 seconds'
WHERE enabled AND EXISTS (SELECT 1 FROM learning_note n WHERE n.owner=u.owner
    AND n.state='ready' AND n.changed_at>now()-interval '7 days');
