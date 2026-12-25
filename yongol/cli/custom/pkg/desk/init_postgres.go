package desk

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
)

// 새 PGDATA의 최초 초기화 전용이다. 실행 인자나 로그로 비밀번호를 전하지 않는다.
func newInitPostgres() (map[string]map[string][]byte, error) {
	inputs := map[string]map[string][]byte{}
	var script strings.Builder
	script.WriteString(`#!/bin/sh
(
 set +x
 set -eu
 unset PGHOST PGHOSTADDR PGSERVICE PGSERVICEFILE PGOPTIONS
 psql -X -w -q -U postgres -d postgres -v ON_ERROR_STOP=1 > /dev/null 2>&1 <<'INIT_POSTGRES'
SET log_statement='none';
SET log_min_error_statement='panic';
SET log_min_duration_statement=-1;
SET password_encryption='scram-sha-256';
BEGIN;
`)
	for _, a := range []struct{ role, db, key string }{
		{"postgres", "postgres", "postgres/postgres-admin"},
		{"msgman", "tongmun", "msgman/msgman-db"},
		{"msgman_bootstrap", "tongmun", "msgman/msgman-bootstrap-db"},
		{"tongmun", "tongmun", "tongmun/tongmun-db"},
		{"trman", "tongmun", "trman/trman-db"},
		{"frontman", "frontman", "frontman/frontman-db"},
		{"roleman", "roleman", "roleman/roleman-db"},
		{"gateman", "gateman", "gateman/gateman-tongmun-db"},
		{"trman_web_frontman", "tongmun", "frontman/frontman-trman-db"},
		{"trman_web_gateman", "tongmun", "gateman/gateman-trman-db"},
		{"trman_web_roleman", "tongmun", "roleman/roleman-trman-db"},
		{"trman_web_tongmun", "tongmun", "tongmun/tongmun-trman-db"},
	} {
		var key [32]byte
		if _, err := rand.Read(key[:]); err != nil {
			return nil, err
		}
		value := hex.EncodeToString(key[:])
		if a.role != "postgres" {
			script.WriteString("CREATE ROLE " + a.role + " LOGIN PASSWORD '" + value + "';\n")
		}
		switch a.role {
		case "postgres", "msgman":
			inputs[a.key] = map[string][]byte{"password": []byte(value)}
		default:
			inputs[a.key] = map[string][]byte{"pgpass": []byte("postgres.postgres.svc:5432:" + a.db + ":" + a.role + ":" + value + "\n")}
			if a.role == "gateman" {
				inputs[a.key]["database"] = []byte(a.db)
				inputs[a.key]["username"] = []byte(a.role)
			}
		}
	}
	script.WriteString(`CREATE ROLE msgman_registry_owner NOLOGIN NOINHERIT;
GRANT msgman_registry_owner TO msgman_bootstrap;
COMMIT;
CREATE DATABASE tongmun OWNER postgres;
CREATE DATABASE frontman OWNER frontman;
CREATE DATABASE roleman OWNER roleman;
CREATE DATABASE gateman OWNER postgres;
REVOKE ALL ON DATABASE tongmun,frontman,roleman,gateman FROM PUBLIC;
GRANT CONNECT ON DATABASE tongmun TO msgman_bootstrap,msgman,tongmun,trman,trman_web_frontman,trman_web_gateman,trman_web_roleman,trman_web_tongmun;
GRANT CONNECT ON DATABASE gateman TO gateman;
\connect tongmun
BEGIN;
CREATE SCHEMA tongmun AUTHORIZATION msgman_bootstrap;
CREATE SCHEMA trman AUTHORIZATION msgman_bootstrap;
COMMIT;
\connect gateman
BEGIN;


CREATE SCHEMA "gateman";
REVOKE ALL ON SCHEMA "gateman" FROM PUBLIC;

CREATE TABLE "gateman".ip_sites (
    site     text   PRIMARY KEY CHECK (octet_length(site) BETWEEN 1 AND 253),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0)
);

CREATE TABLE "gateman".ip_blocks (
    site     text    NOT NULL REFERENCES "gateman".ip_sites (site),
    ip       inet    NOT NULL CHECK (masklen(ip) = CASE family(ip) WHEN 4 THEN 32 ELSE 128 END),
    until    bigint  NOT NULL CHECK (until > 0),
    duration bigint  NOT NULL CHECK (duration BETWEEN 60 AND 86400), -- 이번 차단을 확정할 때의 기간
    revision bigint  NOT NULL CHECK (revision > 0),                  -- 이번 차단을 만든 세대
    active   boolean NOT NULL,                                       -- 거짓이면 다음 단계를 정하려고 남긴 기록
    PRIMARY KEY (site, ip)
);

CREATE INDEX ip_blocks_until ON "gateman".ip_blocks (site, active, until);

GRANT USAGE ON SCHEMA "gateman" TO "gateman";
GRANT SELECT, INSERT (site), UPDATE (revision) ON "gateman".ip_sites TO "gateman";
GRANT SELECT, INSERT, UPDATE, DELETE ON "gateman".ip_blocks TO "gateman";

CREATE TABLE "gateman".gate_audit (
    observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    decision integer NOT NULL CHECK (decision = 0 OR decision BETWEEN 400 AND 599)
);
GRANT INSERT (decision) ON "gateman".gate_audit TO "gateman";

COMMIT;
INIT_POSTGRES
)
`)
	inputs["postgres/postgres-bootstrap"] = map[string][]byte{"init.sh": []byte(script.String())}
	return inputs, nil
}
