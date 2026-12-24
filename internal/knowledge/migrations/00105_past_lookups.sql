-- Reads of the past by the thing a fact is about, and of the quotes of a fact, go to their versions instead of
-- rebuilding every fact of the namespace.

-- +goose Up
CREATE INDEX versions_subject ON versions (tenant, namespace, kind, (data->>'subject_id'))
    WHERE (data->>'subject_id') IS NOT NULL;
CREATE INDEX versions_object ON versions (tenant, namespace, kind, (data->>'object_id'))
    WHERE (data->>'object_id') IS NOT NULL;
CREATE INDEX versions_target ON versions (tenant, namespace, kind, (data->>'target_id'))
    WHERE (data->>'target_id') IS NOT NULL;

-- +goose Down
DROP INDEX versions_target;
DROP INDEX versions_object;
DROP INDEX versions_subject;
