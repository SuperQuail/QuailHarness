package migrate

import (
	"database/sql"
	"os"
	"regexp"
	"strings"
	"testing"

	"ariga.io/atlas/sql/sqlite"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	"entgo.io/ent/schema/field"
	_ "modernc.org/sqlite"
)

func TestCoreDictionary(t *testing.T) {
	doc, err := os.ReadFile("../../../../../docs/02-architecture/core-schema.md")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(string(doc), `<a id="core-storage"></a>`)
	body, _, _ = strings.Cut(body, `<a id="app-storage"></a>`)
	blocks := strings.Split(body, "\n### `")
	if len(Tables) != 6 || len(blocks)-1 != len(Tables) {
		t.Fatalf("expected 6 tables, got %d generated tables and %d documented tables", len(Tables), len(blocks)-1)
	}
	byName := map[string]*schema.Table{}
	for _, tbl := range Tables {
		byName[tbl.Name] = tbl
	}
	fields := regexp.MustCompile("(?m)^\\| `(\\w+)` \\| (\\w+\\??) \\|")
	keys := regexp.MustCompile("(唯一键|索引) `\\(([^)]+)\\)`")
	types := map[string]field.Type{
		"String": field.TypeString, "JSON": field.TypeJSON,
		"Bytes": field.TypeBytes, "Bool": field.TypeBool,
		"Time": field.TypeTime, "Int64": field.TypeInt64,
	}
	for _, block := range blocks[1:] {
		name, _, _ := strings.Cut(block, "`")
		tbl := byName[name]
		if tbl == nil {
			t.Fatalf("unknown or duplicate table %s", name)
		}
		delete(byName, name)
		t.Run(name, func(t *testing.T) {
			if len(tbl.PrimaryKey) != 1 || tbl.PrimaryKey[0].Name != "id" {
				t.Fatalf("invalid primary key")
			}
			columns := map[string]string{"id": "String", "created_at": "Time", "updated_at": "Time", "version": "Int64"}
			for _, m := range fields.FindAllStringSubmatch(block, -1) {
				columns[m[1]] = m[2]
			}
			if len(columns) != len(tbl.Columns) {
				t.Errorf("expected %d columns, got %d", len(columns), len(tbl.Columns))
			}
			for col, typ := range columns {
				actual, ok := tbl.Column(col)
				if !ok || actual.Type != types[strings.TrimSuffix(typ, "?")] || actual.Nullable != strings.HasSuffix(typ, "?") {
					t.Errorf("expected %s %s", col, typ)
				}
			}
			indexes := map[string]bool{}
			for _, idx := range tbl.Indexes {
				names := make([]string, len(idx.Columns))
				for i, c := range idx.Columns {
					names[i] = c.Name
				}
				indexes[strings.Join(names, ", ")] = idx.Unique
			}
			for _, m := range keys.FindAllStringSubmatch(block, -1) {
				if unique, ok := indexes[m[2]]; !ok || unique != (m[1] == "唯一键") {
					t.Errorf("expected %s", m[0])
				}
			}
		})
	}
}

// Inspect what SQLite actually installed. Running the same migration twice
// exercises database reopen idempotency.
func TestPhysicalSchema(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for range 2 {
		m := NewSchema(entsql.OpenDB(dialect.SQLite, db))
		tbls, err := schema.CopyTables(Tables)
		if err != nil {
			t.Fatal(err)
		}
		if err := Create(t.Context(), m, tbls, WithForeignKeys(false)); err != nil {
			t.Fatal(err)
		}
	}
	dbInspector, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := dbInspector.InspectSchema(t.Context(), "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(actual.Tables) != len(Tables) {
		t.Fatalf("got %d tables, expected %d", len(actual.Tables), len(Tables))
	}
	for _, tbl := range Tables {
		got, ok := actual.Table(tbl.Name)
		if !ok || len(got.Columns) != len(tbl.Columns) {
			t.Errorf("%s: missing table or column mismatch", tbl.Name)
			continue
		}
		for _, c := range tbl.Columns {
			col, ok := got.Column(c.Name)
			if !ok || col.Type.Null != c.Nullable {
				t.Errorf("%s.%s: missing or wrong nullability", tbl.Name, c.Name)
			}
		}
		for _, idx := range tbl.Indexes {
			key, ok := got.Index(idx.Name)
			if !ok || key.Unique != idx.Unique || len(key.Parts) != len(idx.Columns) {
				t.Errorf("%s: missing or wrong index %s", tbl.Name, idx.Name)
			}
		}
	}
}
