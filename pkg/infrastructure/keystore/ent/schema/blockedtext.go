package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// BlockedText is a call that a guardrail refused, with its texts encrypted (see blockedtext.Row).
type BlockedText struct {
	ent.Schema
}

// Annotations names the table.
func (BlockedText) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "blocked_texts"}}
}

// Fields of a refused call. None but sealed_text comes from what was written in it.
func (BlockedText) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").MaxLen(64).NotEmpty().Immutable(),
		field.String("call_id").MaxRuneLen(255).Immutable(),
		field.Time("created_at").Immutable().SchemaType(precise),
		field.String("key_hash").MaxRuneLen(255).Default("").Immutable(),
		field.String("key_alias").MaxRuneLen(255).Default("").Immutable(),
		field.String("user_id").MaxRuneLen(255).Default("").Immutable(),
		field.String("team_id").MaxRuneLen(255).Default("").Immutable(),
		field.String("guardrail_name").MaxRuneLen(255).Immutable(),
		field.String("guardrail_mode").MaxRuneLen(255).Immutable(),
		field.String("direction").MaxLen(16).Immutable(),
		field.String("call_type").MaxRuneLen(255).Immutable(),
		field.String("model").MaxRuneLen(255).Default("").Immutable(),
		field.Time("expires_at").Optional().Nillable().Immutable().SchemaType(precise),
		field.Text("sealed_text").Sensitive().Immutable().SchemaType(map[string]string{dialect.MySQL: "longtext"}),
	}
}

// Indexes of the refused calls: by the call a log names, and by when they expire.
func (BlockedText) Indexes() []ent.Index {
	return []ent.Index{index.Fields("call_id"), index.Fields("expires_at")}
}
