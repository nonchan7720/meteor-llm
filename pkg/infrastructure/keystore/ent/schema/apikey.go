// Package schema is the database schema of the virtual keys, from which ent generates its client
// (go generate ./pkg/infrastructure/keystore/...).
package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// APIKey is a virtual key, stored by its hash.
type APIKey struct {
	ent.Schema
}

// Annotations names the table.
func (APIKey) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "api_keys"}}
}

// Fields of a key.
func (APIKey) Fields() []ent.Field {
	return []ent.Field{
		// the SHA-256 of the key, hex
		field.String("id").StorageKey("token").MaxLen(64).NotEmpty().Immutable(),
		field.String("key_name").MaxLen(64).Default(""),
		field.String("key_alias").MaxLen(255).Optional().Nillable(),
		field.String("user_id").MaxLen(255).Default(""),
		field.String("team_id").MaxLen(255).Default(""),
		field.JSON("metadata", map[string]any{}).Optional(),
		field.Time("expires_at").Optional().Nillable(),
		field.Bool("blocked").Default(false),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
		field.String("created_by").MaxLen(255).Default(""),
		field.String("updated_by").MaxLen(255).Default(""),
	}
}

// Indexes of the keys.
func (APIKey) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("key_alias").Unique(),
		index.Fields("user_id"),
		index.Fields("team_id"),
	}
}
