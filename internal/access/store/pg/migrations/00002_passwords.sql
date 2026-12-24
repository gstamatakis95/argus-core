-- The usernames and passwords of people who sign in without an identity provider. Only a slow hash of a password is
-- kept. standard says that it is still the one every new installation starts with.

-- +goose Up
CREATE TABLE passwords (
    user_id    text PRIMARY KEY REFERENCES users,
    username   text NOT NULL UNIQUE CHECK (username = lower(username) AND username <> ''),
    hash       text NOT NULL,
    standard   boolean NOT NULL DEFAULT false,
    changed_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE passwords;
