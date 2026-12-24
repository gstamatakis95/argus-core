-- The history of what people decided on one class or property reads its versions by the element.

-- +goose Up
CREATE INDEX versions_element ON versions (tenant, namespace, kind, (data->>'element_id'))
    WHERE (data->>'element_id') IS NOT NULL;

-- +goose Down
DROP INDEX versions_element;
