// Package schema defines Core's cross-database Ent entities.
// Run `go generate ./app/internal/store/ent` after changing any schema.
package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/mixin"
)

// entity is unexported so entc only emits a table for a concrete schema.
type entity struct{ ent.Schema }

func (entity) Mixin() []ent.Mixin { return []ent.Mixin{recordFields{}} }

type recordFields struct{ mixin.Schema }

func utcNow() time.Time { return time.Now().UTC() }

func (recordFields) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").MaxLen(191).NotEmpty().Immutable(),
		field.Time("created_at").Default(utcNow).Immutable().Annotations(entsql.DefaultExpr("CURRENT_TIMESTAMP")),
		field.Time("updated_at").Default(utcNow).UpdateDefault(utcNow).Annotations(entsql.DefaultExpr("CURRENT_TIMESTAMP")),
		field.Int64("version").Default(1).Positive(),
	}
}
