package repository

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// This test is the regression guard for the C1 defect: skill.go queried
// columns (author, permissions, manifest, downloads, rating, rating_count,
// is_verified, skill_installs.status/config) that the baseline migration never
// created. It builds the cumulative schema from the migration files on disk
// and asserts that every identifier skill.go actually uses in SQL exists.

var (
	createTableRe = regexp.MustCompile(`(?i)^\s*CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-zA-Z_][a-zA-Z0-9_]*)\s*\(`)
	addColumnRe   = regexp.MustCompile(`(?i)ALTER\s+TABLE\s+([a-zA-Z_][a-zA-Z0-9_]*)\s+ADD\s+COLUMN\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-zA-Z_][a-zA-Z0-9_]*)`)
	identRe       = regexp.MustCompile(`[a-zA-Z_][a-zA-Z0-9_]*`)
	rawStringRe   = regexp.MustCompile("(?s)`([^`]*)`")
	formatSpecRe  = regexp.MustCompile(`%[0-9]*[a-zA-Z]`)
)

var tableConstraintKeywords = map[string]bool{
	"PRIMARY": true, "UNIQUE": true, "FOREIGN": true,
	"CHECK": true, "CONSTRAINT": true,
}

// SQL words that are not schema identifiers. Contains functions/keywords that
// appear in the raw SQL of skill.go.
var sqlNonColumnWords = map[string]bool{
	"SELECT": true, "INSERT": true, "INTO": true, "VALUES": true,
	"RETURNING": true, "FROM": true, "WHERE": true, "AND": true, "OR": true,
	"UPDATE": true, "SET": true, "DELETE": true, "ORDER": true, "BY": true,
	"DESC": true, "ASC": true, "LIMIT": true, "OFFSET": true, "AS": true,
	"ON": true, "COUNT": true, "COALESCE": true, "AVG": true, "NOW": true,
	"NOT": true, "NULL": true, "IS": true, "EXISTS": true, "IF": true,
	"TABLE": true, "CASE": true, "WHEN": true, "THEN": true, "ELSE": true,
	"END": true, "TRUE": true, "FALSE": true, "DISTINCT": true, "GROUP": true,
}

// cumulativeSchema reads all *.up.sql files in lexical order and returns
// table -> set of columns.
func cumulativeSchema(t *testing.T) map[string]map[string]bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.up.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations found: %v", err)
	}
	sort.Strings(files)

	schema := map[string]map[string]bool{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		scanner := bufio.NewScanner(strings.NewReader(string(data)))
		inCreate := false
		currentTable := ""
		for scanner.Scan() {
			line := scanner.Text()
			if m := createTableRe.FindStringSubmatch(line); m != nil {
				currentTable = m[1]
				if schema[currentTable] == nil {
					schema[currentTable] = map[string]bool{}
				}
				inCreate = true
				continue
			}
			if inCreate {
				if strings.HasPrefix(strings.TrimSpace(line), ");") {
					inCreate = false
					currentTable = ""
					continue
				}
				fields := strings.Fields(strings.TrimSpace(line))
				if len(fields) > 0 {
					col := strings.Trim(fields[0], `"`)
					if identRe.MatchString(col) && !tableConstraintKeywords[strings.ToUpper(col)] {
						schema[currentTable][col] = true
					}
				}
			}
			for _, m := range addColumnRe.FindAllStringSubmatch(string(line), -1) {
				if schema[m[1]] == nil {
					schema[m[1]] = map[string]bool{}
				}
				schema[m[1]][m[2]] = true
			}
		}
		if err := scanner.Err(); err != nil {
			t.Fatalf("scan %s: %v", file, err)
		}
	}
	return schema
}

func TestSkillsSchemaContract_RepositoryColumnsExist(t *testing.T) {
	schema := cumulativeSchema(t)

	// Columns consumed by skill.go / rag.go SELECT+INSERT+UPDATE statements.
	want := map[string][]string{
		"skills": {
			"id", "name", "description", "author", "version", "category",
			"downloads", "rating", "rating_count", "permissions", "manifest",
			"is_verified", "is_published", "created_at", "updated_at",
		},
		"skill_installs": {
			"id", "skill_id", "user_id", "project_id", "status", "config", "installed_at",
		},
		"skill_ratings": {
			"id", "skill_id", "user_id", "rating", "review", "created_at",
		},
		"skill_embeddings": {
			"skill_id", "embedding", "content_text", "created_at", "updated_at",
		},
	}
	for table, cols := range want {
		for _, col := range cols {
			if !schema[table][col] {
				t.Errorf("migration schema is missing %s.%s (required by skill repository/RAG queries)", table, col)
			}
		}
	}

	// The baseline NOT NULL slug/skill_type columns cannot be satisfied by
	// repository.Skill.Create (the Go model has no such fields). A migration
	// must relax them or every INSERT fails.
	var upSQL strings.Builder
	for _, f := range mustMigrationUpFiles(t) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		upSQL.Write(b)
	}
	for _, col := range []string{"slug", "skill_type"} {
		needle := strings.ToUpper("ALTER TABLE skills ALTER COLUMN " + col + " DROP NOT NULL")
		if !strings.Contains(strings.ToUpper(upSQL.String()), needle) {
			t.Errorf("no migration relaxes skills.%s NOT NULL; repository INSERT cannot succeed", col)
		}
	}
}

// TestSkillGoSQLUsesMigratedColumns scans the raw SQL literals in skill.go and
// fails if any identifier is absent from the migrated schema. This catches a
// future query edit that introduces a new column without a migration.
func TestSkillGoSQLUsesMigratedColumns(t *testing.T) {
	schema := cumulativeSchema(t)
	src, err := os.ReadFile("skill.go")
	if err != nil {
		t.Fatalf("read skill.go: %v", err)
	}

	knownTables := map[string]bool{"skills": true, "skill_installs": true, "skill_ratings": true}
	for _, raw := range rawStringRe.FindAllStringSubmatch(string(src), -1) {
		sql := formatSpecRe.ReplaceAllString(raw[1], "")
		if !strings.Contains(sql, "skills") {
			continue
		}
		for _, token := range identRe.FindAllString(sql, -1) {
			upper := strings.ToUpper(token)
			if sqlNonColumnWords[upper] || knownTables[token] {
				continue
			}
			found := false
			for table := range knownTables {
				if schema[table][token] {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("skill.go SQL references %q which is absent from the migrated schema", token)
			}
		}
	}
}

func mustMigrationUpFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.up.sql"))
	if err != nil {
		t.Fatalf("glob migrations: %v", err)
	}
	sort.Strings(files)
	return files
}
