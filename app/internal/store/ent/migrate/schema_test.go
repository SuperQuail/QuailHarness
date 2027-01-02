package migrate

import (
	"database/sql"
	"strings"
	"testing"

	"ariga.io/atlas/sql/sqlite"
	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	driver "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	_ "modernc.org/sqlite"

	model "github.com/superquail/quailharness/app/internal/store/ent/schema"
)

// Compare the generated migration with the declarations, including shared
// fields. A schema edit without regeneration should fail before deploying it.
func TestGeneratedSchema(t *testing.T) {
	models := []ent.Interface{
		model.Session{}, model.Message{}, model.Run{},
		model.Event{}, model.UsageRecord{}, model.Record{},
	}
	tables := make(map[string]*schema.Table)
	for _, table := range Tables {
		tables[table.Name] = table
	}
	if len(Tables) != len(models) || len(tables) != len(models) {
		t.Fatalf("expected %d distinct tables, got %d of %d", len(models), len(tables), len(Tables))
	}
	for _, m := range models {
		var name string
		for _, a := range m.Annotations() {
			if annotation, ok := a.(*entsql.Annotation); ok {
				name = annotation.Table
			}
		}
		table := tables[name]
		if table == nil {
			t.Fatalf("%T: missing or duplicate generated table %q", m, name)
		}
		delete(tables, name)
		t.Run(name, func(t *testing.T) {
			if len(table.PrimaryKey) != 1 || table.PrimaryKey[0].Name != "id" {
				t.Error("expected id as the primary key")
			}
			fields, indexes := m.Fields(), m.Indexes()
			for _, mixin := range m.Mixin() {
				fields = append(fields, mixin.Fields()...)
				indexes = append(indexes, mixin.Indexes()...)
			}
			if len(table.Columns) != len(fields) {
				t.Errorf("expected %d columns, got %d", len(fields), len(table.Columns))
			}
			for _, f := range fields {
				d := f.Descriptor()
				col, ok := table.Column(d.Name)
				if !ok || col.Type != d.Info.Type || col.Nullable != d.Optional {
					t.Errorf("expected %s of type %s, nullable=%v", d.Name, d.Info.Type, d.Optional)
				}
			}
			if len(table.Indexes) != len(indexes) {
				t.Errorf("expected %d indexes, got %d", len(indexes), len(table.Indexes))
			}
			keys := make(map[string]bool)
			for _, idx := range table.Indexes {
				var columns []string
				for _, c := range idx.Columns {
					columns = append(columns, c.Name)
				}
				keys[strings.Join(columns, ",")] = idx.Unique
			}
			for _, i := range indexes {
				d := i.Descriptor()
				key := strings.Join(d.Fields, ",")
				if unique, ok := keys[key]; !ok || unique != d.Unique {
					t.Errorf("expected index (%s), unique=%v", key, d.Unique)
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
		m := NewSchema(driver.OpenDB(dialect.SQLite, db))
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
		if got.PrimaryKey == nil || len(got.PrimaryKey.Parts) != 1 || got.PrimaryKey.Parts[0].C == nil || got.PrimaryKey.Parts[0].C.Name != "id" {
			t.Errorf("%s: expected id as the primary key", tbl.Name)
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
				continue
			}
			for pos, c := range idx.Columns {
				if col := key.Parts[pos].C; col == nil || col.Name != c.Name {
					t.Errorf("%s: expected column %d of %s to be %s", tbl.Name, pos, idx.Name, c.Name)
				}
			}
		}
	}
}
