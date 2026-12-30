-- Access: people and agents, how they sign in, workspaces, teams, roles, grants, invites and the audit log. Every table
-- that belongs to a workspace carries its tenant and has the row-level security policy argus_scope, forced, so the
-- program's role sees only the tenant bound with set_config('argus.tenant'). A person also sees their own memberships
-- and tokens and the invites to their verified address ('argus.user', 'argus.email'), and whoever presents an access
-- token its one row ('argus.token'), because nobody knows the tenant before it is read.

CREATE TABLE users (
    id           text PRIMARY KEY,
    email        text NOT NULL,
    name         text NOT NULL DEFAULT '',
    picture      text NOT NULL DEFAULT '',
    kind         text NOT NULL DEFAULT 'person' CHECK (kind IN ('person', 'agent')),
    verified     boolean NOT NULL DEFAULT false,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX users_email ON users (lower(email));

CREATE TABLE logins (
    provider     text NOT NULL,
    subject      text NOT NULL,
    user_id      text NOT NULL REFERENCES users,
    email        text NOT NULL DEFAULT '',
    groups       text[],
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (provider, subject)
);
CREATE INDEX logins_user ON logins (user_id);

-- The usernames and passwords of people who sign in without an identity provider. Only a slow hash of a password is
-- kept. standard says that it is still the one every new installation starts with.
CREATE TABLE passwords (
    user_id    text PRIMARY KEY REFERENCES users,
    username   text NOT NULL UNIQUE CHECK (username = lower(username) AND username <> ''),
    hash       text NOT NULL,
    standard   boolean NOT NULL DEFAULT false,
    changed_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tokens (
    id         text PRIMARY KEY,
    tenant     text NOT NULL DEFAULT '',
    user_id    text NOT NULL REFERENCES users,
    name       text NOT NULL DEFAULT '',
    hash       text NOT NULL,
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz,
    used_at    timestamptz
);
CREATE INDEX tokens_user ON tokens (user_id, tenant);

CREATE TABLE workspaces (
    tenant         text PRIMARY KEY CHECK (tenant ~ '^[a-z0-9][a-z0-9_-]{0,62}$'),
    name           text NOT NULL,
    created_by     text NOT NULL,
    state          text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'paused', 'deleting')),
    created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE members (
    tenant     text NOT NULL REFERENCES workspaces ON DELETE CASCADE,
    user_id    text NOT NULL REFERENCES users,
    role       text NOT NULL,
    invited_by text NOT NULL DEFAULT '',
    joined_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant, user_id)
);
CREATE INDEX members_user ON members (user_id);

CREATE TABLE handles (
    tenant  text NOT NULL REFERENCES workspaces ON DELETE CASCADE,
    key     text NOT NULL,
    user_id text NOT NULL,
    handle  text NOT NULL,
    PRIMARY KEY (tenant, key),
    UNIQUE (tenant, user_id)
);

CREATE TABLE teams (
    tenant      text NOT NULL REFERENCES workspaces ON DELETE CASCADE,
    id          text NOT NULL,
    name        text NOT NULL,
    description text NOT NULL DEFAULT '',
    follows     text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant, id)
);
CREATE UNIQUE INDEX teams_name ON teams (tenant, lower(name));

CREATE TABLE team_members (
    tenant  text NOT NULL,
    team_id text NOT NULL,
    user_id text NOT NULL,
    PRIMARY KEY (tenant, team_id, user_id),
    FOREIGN KEY (tenant, team_id) REFERENCES teams ON DELETE CASCADE,
    FOREIGN KEY (tenant, user_id) REFERENCES members ON DELETE CASCADE
);

CREATE TABLE roles (
    tenant      text NOT NULL REFERENCES workspaces ON DELETE CASCADE,
    id          text NOT NULL,
    name        text NOT NULL,
    description text NOT NULL DEFAULT '',
    actions     text[] NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant, id)
);
CREATE UNIQUE INDEX roles_name ON roles (tenant, lower(name));

CREATE TABLE grants (
    tenant       text NOT NULL REFERENCES workspaces ON DELETE CASCADE,
    id           text NOT NULL,
    subject_kind text NOT NULL CHECK (subject_kind IN ('user', 'team')),
    subject_id   text NOT NULL,
    role         text NOT NULL,
    namespace    text NOT NULL DEFAULT '',
    created_by   text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant, id),
    UNIQUE (tenant, subject_kind, subject_id, namespace)
);

CREATE TABLE invites (
    tenant     text NOT NULL REFERENCES workspaces ON DELETE CASCADE,
    id         text NOT NULL,
    email      text NOT NULL CHECK (email = lower(email)),
    role       text NOT NULL,
    role_name  text NOT NULL DEFAULT '',
    team_ids   text[] NOT NULL DEFAULT '{}',
    team_names text[] NOT NULL DEFAULT '{}',
    grants     jsonb NOT NULL DEFAULT '[]',
    message    text NOT NULL DEFAULT '',
    state      text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'accepted', 'rejected', 'revoked', 'expired')),
    invited_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    decided_at timestamptz,
    decided_by text NOT NULL DEFAULT '',
    PRIMARY KEY (tenant, id)
);
CREATE UNIQUE INDEX invites_one_pending ON invites (tenant, email) WHERE state = 'pending';
CREATE INDEX invites_inbox ON invites (email, created_at DESC);

CREATE TABLE audit (
    tenant      text NOT NULL REFERENCES workspaces ON DELETE CASCADE,
    id          bigint GENERATED ALWAYS AS IDENTITY,
    at          timestamptz NOT NULL DEFAULT now(),
    actor_id    text NOT NULL,
    action      text NOT NULL,
    target_kind text NOT NULL,
    target_id   text NOT NULL,
    summary     text NOT NULL,
    details     jsonb NOT NULL DEFAULT '{}',
    PRIMARY KEY (tenant, id)
);

CREATE TABLE grant_changes (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant     text NOT NULL,
    grant_id   text NOT NULL,
    op         text NOT NULL CHECK (op IN ('put', 'delete')),
    record     jsonb NOT NULL,
    attempts   int NOT NULL DEFAULT 0,
    next_at    timestamptz NOT NULL DEFAULT now(),
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX grant_changes_due ON grant_changes (next_at);
CREATE INDEX grant_changes_tenant ON grant_changes (tenant);

CREATE TABLE followed_grants (
    tenant    text NOT NULL,
    grant_id  text NOT NULL,
    followed_id text NOT NULL,
    PRIMARY KEY (tenant, grant_id)
);

ALTER TABLE workspaces ENABLE ROW LEVEL SECURITY;
ALTER TABLE workspaces FORCE ROW LEVEL SECURITY;
CREATE POLICY argus_scope ON workspaces
    USING (tenant = current_setting('argus.tenant', true)
        OR EXISTS (SELECT 1 FROM members m WHERE m.tenant = workspaces.tenant
                   AND m.user_id = current_setting('argus.user', true))
        OR EXISTS (SELECT 1 FROM invites i WHERE i.tenant = workspaces.tenant
                   AND i.email = current_setting('argus.email', true)))
    WITH CHECK (tenant = current_setting('argus.tenant', true));

ALTER TABLE members ENABLE ROW LEVEL SECURITY;
ALTER TABLE members FORCE ROW LEVEL SECURITY;
CREATE POLICY argus_scope ON members
    USING (tenant = current_setting('argus.tenant', true) OR user_id = current_setting('argus.user', true))
    WITH CHECK (tenant = current_setting('argus.tenant', true));

ALTER TABLE invites ENABLE ROW LEVEL SECURITY;
ALTER TABLE invites FORCE ROW LEVEL SECURITY;
CREATE POLICY argus_scope ON invites
    USING (tenant = current_setting('argus.tenant', true) OR email = current_setting('argus.email', true))
    WITH CHECK (tenant = current_setting('argus.tenant', true));

ALTER TABLE teams ENABLE ROW LEVEL SECURITY;
ALTER TABLE teams FORCE ROW LEVEL SECURITY;
CREATE POLICY argus_scope ON teams USING (tenant = current_setting('argus.tenant', true));

ALTER TABLE team_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE team_members FORCE ROW LEVEL SECURITY;
CREATE POLICY argus_scope ON team_members USING (tenant = current_setting('argus.tenant', true));

ALTER TABLE handles ENABLE ROW LEVEL SECURITY;
ALTER TABLE handles FORCE ROW LEVEL SECURITY;
CREATE POLICY argus_scope ON handles USING (tenant = current_setting('argus.tenant', true));

ALTER TABLE tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE tokens FORCE ROW LEVEL SECURITY;
CREATE POLICY argus_scope ON tokens
    USING ((tenant <> '' AND tenant = current_setting('argus.tenant', true))
        OR user_id = current_setting('argus.user', true) OR id = current_setting('argus.token', true))
    WITH CHECK ((tenant <> '' AND tenant = current_setting('argus.tenant', true))
        OR user_id = current_setting('argus.user', true) OR id = current_setting('argus.token', true));

ALTER TABLE roles ENABLE ROW LEVEL SECURITY;
ALTER TABLE roles FORCE ROW LEVEL SECURITY;
CREATE POLICY argus_scope ON roles USING (tenant = current_setting('argus.tenant', true));

ALTER TABLE grants ENABLE ROW LEVEL SECURITY;
ALTER TABLE grants FORCE ROW LEVEL SECURITY;
CREATE POLICY argus_scope ON grants USING (tenant = current_setting('argus.tenant', true));

ALTER TABLE audit ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit FORCE ROW LEVEL SECURITY;
CREATE POLICY argus_scope ON audit USING (tenant = current_setting('argus.tenant', true));

ALTER TABLE grant_changes ENABLE ROW LEVEL SECURITY;
CREATE POLICY argus_scope ON grant_changes USING (tenant = current_setting('argus.tenant', true));
ALTER TABLE followed_grants ENABLE ROW LEVEL SECURITY;
CREATE POLICY argus_scope ON followed_grants USING (tenant = current_setting('argus.tenant', true));
