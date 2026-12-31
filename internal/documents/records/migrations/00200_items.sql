-- additive: older versions write records without their items, and those are filled in later
-- items has the objects of each list with the texts under each path in them, so that a filter can hold for one of
-- them: {"lines[]": [{"sku": ["A-1"], "price": ["9"]}]}. It is empty until a record is read by a version that knows it.

ALTER TABLE records ADD COLUMN items jsonb;
CREATE INDEX records_unread ON records (tenant, namespace) WHERE items IS NULL;
