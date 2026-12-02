package database

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestMigrationVersion(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantVer int
		wantOK  bool
	}{
		{"standard", "000001_init_schema.up.sql", 1, true},
		{"five-digit", "000123_add_users.up.sql", 123, true},
		{"down", "000001_init_schema.down.sql", 1, true},
		{"no_underscore", "migration.sql", 0, false},
		{"no_numeric_prefix", "abc_init.up.sql", 0, false},
		{"empty", "", 0, false},
		{"single_digit", "1_test.up.sql", 1, true},
		{"zero", "000000_init.up.sql", 0, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotVer, gotOK := migrationVersion(tt.input)
			if gotVer != tt.wantVer || gotOK != tt.wantOK {
				t.Errorf("migrationVersion(%q) = (%d, %v), want (%d, %v)",
					tt.input, gotVer, gotOK, tt.wantVer, tt.wantOK)
			}
		})
	}
}

func TestMigrationVersion_SortOrder(t *testing.T) {
	versions := []string{
		"000010_later.up.sql",
		"000001_first.up.sql",
		"000005_middle.up.sql",
	}
	expected := []int{10, 1, 5}
	for i, v := range versions {
		ver, ok := migrationVersion(v)
		if !ok {
			t.Fatalf("migrationVersion(%q) returned !ok", v)
		}
		if ver != expected[i] {
			t.Errorf("migrationVersion(%q) = %d, want %d", v, ver, expected[i])
		}
	}
}

func TestIndexMigrations(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"000001_init.up.sql", "000001_init.down.sql",
		"000002_more.up.sql", "000002_more.down.sql",
		"readme.txt",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("SELECT 1;"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	up, err := indexMigrations(dir, "up")
	if err != nil {
		t.Fatalf("indexMigrations(up): %v", err)
	}
	if len(up) != 2 || up[1] == "" || up[2] == "" {
		t.Fatalf("up map = %#v, want versions 1 and 2", up)
	}

	down, err := indexMigrations(dir, "down")
	if err != nil {
		t.Fatalf("indexMigrations(down): %v", err)
	}
	if len(down) != 2 || down[1] == "" || down[2] == "" {
		t.Fatalf("down map = %#v, want versions 1 and 2", down)
	}
}

func TestDownPlan(t *testing.T) {
	available := map[int]string{1: "1.down.sql", 2: "2.down.sql", 3: "3.down.sql"}

	got, err := downPlan([]int{1, 2, 3}, available, 1)
	if err != nil {
		t.Fatalf("downPlan(1): %v", err)
	}
	if len(got) != 1 || got[0] != 3 {
		t.Fatalf("downPlan(1) = %v, want [3]", got)
	}

	got, err = downPlan([]int{3, 1, 2}, available, 0)
	if err != nil {
		t.Fatalf("downPlan(all): %v", err)
	}
	want := []int{3, 2, 1}
	if len(got) != len(want) {
		t.Fatalf("downPlan(all) = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("downPlan(all) = %v, want %v", got, want)
		}
	}

	if _, err := downPlan([]int{4}, available, 0); err == nil {
		t.Fatal("downPlan with no down file: expected error, got nil")
	}
}

func TestMigrateDown_EmptyDir(t *testing.T) {
	dir := t.TempDir()
	reverted, err := MigrateDown(context.Background(), nil, dir, 1)
	if err != nil {
		t.Fatalf("expected nil error for empty dir, got %v", err)
	}
	if reverted != 0 {
		t.Fatalf("reverted = %d, want 0", reverted)
	}
}

func TestMigrate_EmptyDir(t *testing.T) {
	dir := t.TempDir()
	err := Migrate(context.Background(), nil, dir)
	if err != nil {
		t.Fatalf("expected nil error for empty dir, got %v", err)
	}
}

func TestMigrate_NoMatchingFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("not a migration"), 0644)
	err := Migrate(context.Background(), nil, dir)
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
}

func TestMigrate_NonExistentDir(t *testing.T) {
	err := Migrate(context.Background(), nil, "/nonexistent/path/xyz")
	if err != nil {
		t.Fatalf("expected nil error for nonexistent dir, got %v", err)
	}
}

func TestMigrate_BadGlobPattern(t *testing.T) {
	err := Migrate(context.Background(), nil, "[")
	if err == nil {
		t.Fatal("expected error for bad glob pattern")
	}
}
