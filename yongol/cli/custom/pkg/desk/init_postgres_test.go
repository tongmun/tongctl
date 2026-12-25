package desk

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInitPostgresInputs(t *testing.T) {
	seen := map[string]bool{}
	for range 2 {
		m, e := newInitPostgres()
		if e != nil || len(m) != 13 {
			t.Fatal("DB 입력 생성 실패")
		}
		script := string(m["postgres/postgres-bootstrap"]["init.sh"])
		for name, fields := range m {
			if name == "postgres/postgres-bootstrap" {
				continue
			}
			key := string(fields["password"])
			if pass := fields["pgpass"]; pass != nil {
				p := strings.Split(strings.TrimSpace(string(pass)), ":")
				if len(p) != 5 || p[0] != "postgres.postgres.svc" || p[1] != "5432" {
					t.Fatal("pgpass 주소 오류", name)
				}
				key = p[4]
				if !strings.Contains(script, "CREATE ROLE "+p[3]+" LOGIN PASSWORD '"+key+"'") {
					t.Fatal("역할 불일치", name)
				}
			}
			if len(key) != 64 || seen[key] {
				t.Fatal("비밀값 생성 또는 독립성 오류", name)
			}
			seen[key] = true
		}
		if strings.Contains(script, string(m["postgres/postgres-admin"]["password"])) {
			t.Fatal("관리자 암호 복제")
		}
	}
}

func TestInitPostgresIsolated(t *testing.T) {
	bin := "/usr/lib/postgresql/16/bin"
	if _, err := os.Stat(bin + "/pg_ctl"); err != nil || os.Geteuid() == 0 {
		t.Skip("PostgreSQL 16 일반 사용자 필요")
	}
	dir := t.TempDir()
	data := filepath.Join(dir, "db")
	run := func(stdin, tool string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, tool, args...)
		cmd.Env = []string{"LC_ALL=C", "PATH=" + bin + ":/usr/bin:/bin", "HOME=" + dir, "TEST_SOCKET=" + dir}
		cmd.Stdin = strings.NewReader(stdin)
		b, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("격리 DB 명령 실패 %s", tool)
		}
		return strings.TrimSpace(string(b))
	}
	run("", bin+"/initdb", "-D", data, "-U", "postgres", "-A", "trust", "--no-sync", "-E", "UTF8")
	run("", bin+"/pg_ctl", "-D", data, "-o", "-c listen_addresses='' -k "+dir, "-l", dir+"/log", "-w", "start")
	defer run("", bin+"/pg_ctl", "-D", data, "-m", "fast", "-w", "stop")
	m, e := newInitPostgres()
	if e != nil {
		t.Fatal("생성 실패")
	}
	script := m["postgres/postgres-bootstrap"]["init.sh"]
	if bytes.Count(script, []byte("psql -X")) != 1 {
		t.Fatal("격리 연결 대상 확인 불가")
	}
	raw := strings.Replace(string(script), "psql -X", `psql -h "$TEST_SOCKET" -X`, 1)
	if run(raw, "/bin/sh") != "" {
		t.Fatal("초기화 시 출력 발생")
	}
	for db, q := range map[string]string{
		"tongmun":  "SELECT pg_has_role('msgman_bootstrap','msgman_registry_owner','USAGE') AND NOT has_database_privilege('gateman','tongmun','CONNECT') AND has_database_privilege('trman_web_tongmun','tongmun','CONNECT') AND has_schema_privilege('msgman_bootstrap','trman','CREATE') AND NOT has_schema_privilege('trman','trman','CREATE')",
		"gateman":  "SELECT has_column_privilege('gateman','gateman.gate_audit','decision','INSERT') AND NOT has_table_privilege('gateman','gateman.gate_audit','SELECT') AND NOT has_database_privilege('msgman','gateman','CONNECT')",
		"frontman": "SELECT has_database_privilege('frontman','frontman','CREATE') AND NOT has_database_privilege('trman','frontman','CONNECT')",
		"roleman":  "SELECT has_database_privilege('roleman','roleman','CREATE') AND NOT has_database_privilege('frontman','roleman','CONNECT')",
	} {
		if run("", bin+"/psql", "-h", dir, "-U", "postgres", "-d", db, "-XAtwq", "-c", q) != "t" {
			t.Fatal("권한 불일치", db)
		}
	}
}
