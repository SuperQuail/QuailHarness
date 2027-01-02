package schema

import (
	"encoding/json"
	"math"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// JSON keeps the generated field type stable across Go versions where
// encoding/json.RawMessage may alias encoding/json/jsontext.Value.
type JSON []byte

func (v JSON) MarshalJSON() ([]byte, error)  { return json.RawMessage(v).MarshalJSON() }
func (v *JSON) UnmarshalJSON(b []byte) error { return (*json.RawMessage)(v).UnmarshalJSON(b) }

// Record stores bucketed key-value entries for runtime state and host buckets.
type Record struct{ entity }

func (Record) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("quail_records")}
}

func (Record) Fields() []ent.Field {
	return []ent.Field{
		field.String("bucket").MaxLen(191),
		field.String("record_key").MaxLen(512),
		field.Bytes("data").MaxLen(math.MaxUint32).Optional().Nillable(),
	}
}

func (Record) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("bucket", "record_key").Unique(),
		index.Fields("bucket"),
	}
}

// Session stores managed conversation metadata and frozen runtime settings.
type Session struct{ entity }

func (Session) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("quail_sessions")}
}

func (Session) Fields() []ent.Field {
	return []ent.Field{
		field.String("scope").MaxLen(191).Default(""),
		field.String("parent_id").MaxLen(191).Optional().Nillable(),
		field.String("title").MaxLen(512).Default(""),
		field.String("model_id").MaxLen(191).Default(""),
		field.String("access_mode").MaxLen(64).Default(""),
		field.Int64("control_version").Default(1),
		field.Bool("temporary").Default(false),
		field.JSON("runtime_state", JSON{}).Optional(),
	}
}

func (Session) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("scope", "updated_at"),
		index.Fields("parent_id"),
	}
}

// Message stores committed transcript messages per session.
type Message struct{ entity }

func (Message) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("quail_messages")}
}

func (Message) Fields() []ent.Field {
	return []ent.Field{
		field.String("session_id").MaxLen(191),
		field.Int64("seq"),
		field.String("role").MaxLen(32),
		field.Int64("revision").Default(1),
		field.JSON("body", JSON{}),
	}
}

func (Message) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("session_id", "seq"),
	}
}

// Run stores conversation turns and orchestration state.
type Run struct{ entity }

func (Run) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("quail_runs")}
}

func (Run) Fields() []ent.Field {
	return []ent.Field{
		field.String("session_id").MaxLen(191),
		field.String("scope").MaxLen(191).Default(""),
		field.String("request_key").MaxLen(255).Optional().Nillable(),
		field.String("state").MaxLen(32),
		field.String("model_id").MaxLen(191).Default(""),
		field.Int64("control_version").Default(1),
		field.Time("started_at").Optional().Nillable(),
		field.Time("ended_at").Optional().Nillable(),
		field.JSON("runtime_state", JSON{}).Optional(),
	}
}

func (Run) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("session_id", "created_at"),
		// Cover the sidebar winner and timeline anchors without reading runtime_state.
		index.Fields("session_id", "started_at", "id", "state"),
		index.Fields("request_key"),
	}
}

// Event stores persistent run events along with audit/decision summaries.
type Event struct{ entity }

func (Event) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("quail_events")}
}

func (Event) Fields() []ent.Field {
	return []ent.Field{
		field.String("run_id").MaxLen(191),
		field.Int64("seq"),
		field.String("kind").MaxLen(64),
		field.String("task_id").MaxLen(191).Optional().Nillable(),
		field.String("instance_id").MaxLen(191).Optional().Nillable(),
		field.String("outcome").MaxLen(64).Optional().Nillable(),
		field.Text("decision_reason").Optional().Nillable(),
		field.JSON("payload", JSON{}).Optional(),
	}
}

func (Event) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("run_id", "seq").Unique(),
	}
}

// UsageRecord stores per-dispatch model token counts and billing receipts.
type UsageRecord struct{ entity }

func (UsageRecord) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("quail_usage_records")}
}

func (UsageRecord) Fields() []ent.Field {
	return []ent.Field{
		field.String("run_id").MaxLen(191),
		field.String("task_id").MaxLen(191),
		field.String("provider").MaxLen(191).Default(""),
		field.String("model").MaxLen(191).Default(""),
		field.String("model_version").MaxLen(191).Optional().Nillable(),
		field.Int64("input_tokens").Optional().Nillable(),
		field.Int64("output_tokens").Optional().Nillable(),
		field.Int64("cache_read_tokens").Optional().Nillable(),
		field.Int64("cache_write_tokens").Optional().Nillable(),
		field.String("unit_price_version").MaxLen(191).Optional().Nillable(),
		field.Int64("cost_usd").Optional().Nillable(),
		field.String("cost_source").MaxLen(64).Default("unknown"),
		field.String("outcome").MaxLen(64).Default(""),
		field.Bool("billable").Optional().Nillable(),
		field.Text("model_switch_reason").Optional().Nillable(),
		field.JSON("raw", JSON{}).Optional(),
	}
}

func (UsageRecord) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("run_id", "created_at"),
		index.Fields("task_id"),
	}
}
