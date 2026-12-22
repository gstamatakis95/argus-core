-- The review schema: review items, rules and review tags (Python's store.py), the team's tables (team.py) and
-- the learner's log (active.py). Table and column names are the Python ones.

-- +goose Up
CREATE TABLE review_items (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  kind       text,
  target_id  text,
  payload    jsonb,
  status     text,
  priority   double precision,
  confidence double precision,
  reason     text,
  decided_by text,
  created_at text,
  decided_at text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX review_items_kind ON review_items (tenant, namespace, kind);
CREATE INDEX review_items_target_id ON review_items (tenant, namespace, target_id);
CREATE INDEX review_items_status ON review_items (tenant, namespace, status);
SELECT scope_wall('review_items');

CREATE TABLE rules (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  kind       text,
  payload    jsonb,
  active     boolean DEFAULT true,
  created_by text,
  source     text,
  created_at text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX rules_kind ON rules (tenant, namespace, kind);
SELECT scope_wall('rules');

CREATE TABLE review_tags (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  target_id   text NOT NULL,
  target_kind text,
  tag         text,
  "by"        text,
  at          text,
  PRIMARY KEY (tenant, namespace, target_id)
);
CREATE INDEX review_tags_tag ON review_tags (tenant, namespace, tag);
SELECT scope_wall('review_tags');

CREATE TABLE team_members (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  name       text,
  email      text,
  role       text,
  token_hash text,
  active     boolean DEFAULT true,
  last_seen  text,
  last_route text,
  created_at text,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('team_members');

CREATE TABLE team_comments (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  target_kind text,
  target_id   text,
  thread_id   text,
  body        text,
  author      text,
  mentions    jsonb,
  resolved    boolean DEFAULT false,
  resolved_by text,
  created_at  text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX team_comments_target_id ON team_comments (tenant, namespace, target_id);
CREATE INDEX team_comments_thread_id ON team_comments (tenant, namespace, thread_id);
SELECT scope_wall('team_comments');

CREATE TABLE team_assignments (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  target_kind text,
  target_id   text,
  assignee    text,
  assigned_by text,
  note        text,
  status      text,
  created_at  text,
  done_at     text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX team_assignments_target_id ON team_assignments (tenant, namespace, target_id);
CREATE INDEX team_assignments_assignee ON team_assignments (tenant, namespace, assignee);
CREATE INDEX team_assignments_status ON team_assignments (tenant, namespace, status);
SELECT scope_wall('team_assignments');

CREATE TABLE team_owners (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  target_id text NOT NULL,
  owner     text,
  set_by    text,
  at        text,
  PRIMARY KEY (tenant, namespace, target_id)
);
CREATE INDEX team_owners_owner ON team_owners (tenant, namespace, owner);
SELECT scope_wall('team_owners');

CREATE TABLE team_notifications (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  member     text,
  kind       text,
  text       text,
  link       text,
  actor      text,
  read       boolean DEFAULT false,
  created_at text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX team_notifications_member ON team_notifications (tenant, namespace, member);
SELECT scope_wall('team_notifications');

CREATE TABLE team_proposals (
  tenant        text NOT NULL,
  namespace     text NOT NULL,
  id            text NOT NULL,
  title         text,
  rationale     text,
  ops           jsonb,
  status        text,
  author        text,
  base_version  text,
  changeset_id  text,
  version_after text,
  decided_by    text,
  decision_note text,
  votes         jsonb,
  created_at    text,
  decided_at    text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX team_proposals_status ON team_proposals (tenant, namespace, status);
SELECT scope_wall('team_proposals');

CREATE TABLE team_events (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  kind       text,
  actor      text,
  text       text,
  link       text,
  target_id  text,
  created_at text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX team_events_kind ON team_events (tenant, namespace, kind);
SELECT scope_wall('team_events');

CREATE TABLE learn_events (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  fact_id     text,
  label       boolean,
  verdict     text,
  p0          double precision,
  p           double precision,
  n_before    bigint,
  property_id text,
  reviewer    text,
  audit       boolean,
  decided_at  text,
  created_at  text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX learn_events_fact_id ON learn_events (tenant, namespace, fact_id);
SELECT scope_wall('learn_events');

CREATE TABLE learn_state (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  key        text NOT NULL,
  value      jsonb,
  created_at text,
  PRIMARY KEY (tenant, namespace, key)
);
SELECT scope_wall('learn_state');

-- +goose Down
DROP TABLE learn_state;
DROP TABLE learn_events;
DROP TABLE team_events;
DROP TABLE team_proposals;
DROP TABLE team_notifications;
DROP TABLE team_owners;
DROP TABLE team_assignments;
DROP TABLE team_comments;
DROP TABLE team_members;
DROP TABLE review_tags;
DROP TABLE rules;
DROP TABLE review_items;
