-- additive: older versions list a dataset of one namespace in all of them
-- A dataset can belong to one namespace, such as a sample. Only that one lists it, and it is deleted with it.

ALTER TABLE datasets ADD COLUMN only_in text;
