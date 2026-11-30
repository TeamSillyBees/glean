CREATE TABLE users(id bigint PRIMARY KEY,name text NOT NULL UNIQUE,role text NOT NULL CHECK(role IN ('maintainer','reader')),salt bytea NOT NULL,password_key bytea NOT NULL);
CREATE TABLE sessions(token_hash bytea PRIMARY KEY,user_id bigint NOT NULL REFERENCES users,expires_at timestamptz NOT NULL);
CREATE INDEX sessions_expiry ON sessions(expires_at);
CREATE TABLE login_attempts(name text PRIMARY KEY,started timestamptz NOT NULL DEFAULT now(),count integer NOT NULL DEFAULT 0);
