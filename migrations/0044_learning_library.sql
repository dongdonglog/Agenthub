-- Keep the owner-scoped library separate from the old rolling projection.
ALTER TABLE learning_user ADD COLUMN library jsonb NOT NULL DEFAULT '[]';

CREATE OR REPLACE FUNCTION invalidate_learning_synthesis() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.state='ready' AND NEW.state='ready'
       AND OLD.lesson IS NOT DISTINCT FROM NEW.lesson AND OLD.practice=NEW.practice THEN
        RETURN NULL;
    END IF;
    UPDATE learning_user SET synthesis=NULL, synthesis_epoch=synthesis_epoch+1,
        synthesis_attempts=0, synthesis_due=now()+interval '45 seconds',
        library=COALESCE((SELECT jsonb_agg(ch ORDER BY pos)
            FROM jsonb_array_elements(library) WITH ORDINALITY AS t(ch,pos)
            WHERE NOT EXISTS (SELECT 1 FROM jsonb_array_elements(ch->'branches') b
                WHERE b->'sources' @> to_jsonb(COALESCE(NEW.id,OLD.id)))), '[]')
    WHERE owner=COALESCE(NEW.owner, OLD.owner);
    RETURN NULL;
END $$;

UPDATE learning_user u SET synthesis=NULL, synthesis_attempts=0, synthesis_due=now()+interval '45 seconds'
WHERE enabled AND EXISTS (SELECT 1 FROM learning_note n WHERE n.owner=u.owner AND n.state='ready');
