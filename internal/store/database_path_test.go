package store

import (
	"os"
	"path/filepath"
	"testing"
)

// 改名后新部署用 balbo.db；只存在旧文件的数据目录继续沿用 meta-gateway.db，两者都在时以新文件为准。
func TestDatabasePathPrefersCurrentAndKeepsLegacy(t *testing.T) {
	dir := t.TempDir()
	if got := DatabasePath(dir); got != filepath.Join(dir, "balbo.db") {
		t.Fatalf("empty dir path = %s", got)
	}
	legacy := filepath.Join(dir, "meta-gateway.db")
	if err := os.WriteFile(legacy, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := DatabasePath(dir); got != legacy {
		t.Fatalf("legacy-only dir path = %s", got)
	}
	current := filepath.Join(dir, "balbo.db")
	if err := os.WriteFile(current, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := DatabasePath(dir); got != current {
		t.Fatalf("both present path = %s", got)
	}
}

// 打开只含旧文件的数据目录时必须读到原有数据，而不是新建空库。
func TestOpenReusesLegacyDatabaseFile(t *testing.T) {
	dir := t.TempDir()
	db, err := OpenTest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 4242`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		from := filepath.Join(dir, "balbo.db"+suffix)
		if _, err := os.Stat(from); err != nil {
			continue
		}
		if err := os.Rename(from, filepath.Join(dir, "meta-gateway.db"+suffix)); err != nil {
			t.Fatal(err)
		}
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var version int
	if err := reopened.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 4242 {
		t.Fatalf("legacy database not reused: user_version=%d err=%v", version, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "balbo.db")); !os.IsNotExist(err) {
		t.Fatalf("open created a new database next to the legacy one, err=%v", err)
	}
}
