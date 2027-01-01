-- additive: a new column that older programs do not write, so a document they read has nothing in it.

-- What happened to the facts of a document when it was read: how many each step let through, and how long it took.
ALTER TABLE doc_reads ADD COLUMN reading jsonb;
