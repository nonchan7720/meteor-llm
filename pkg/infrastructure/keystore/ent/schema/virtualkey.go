// Package schema is the database schema of the virtual keys, from which ent generates its client
// (go generate ./pkg/infrastructure/keystore/...).
package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// VirtualKey is a virtual key, stored by its hash.
type VirtualKey struct {
	ent.Schema
}

// Annotations names the table.
func (VirtualKey) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "api_keys"}}
}

// precise keeps a time's fraction where the column type would drop it: MySQL's datetime is to the
// second, and LiteLLM's times are to the millisecond.
var precise = map[string]string{dialect.MySQL: "datetime(6)"}

// Fields of a key.
func (VirtualKey) Fields() []ent.Field {
	return []ent.Field{
		// the SHA-256 of the key, hex
		field.String("id").StorageKey("token").MaxLen(64).NotEmpty().Immutable(),
		field.String("key_name").MaxLen(64).Default(""),
		field.String("key_alias").MaxRuneLen(255).Optional().Nillable(),
		field.String("user_id").MaxRuneLen(255).Default(""),
		field.String("team_id").MaxRuneLen(255).Default(""),
		field.JSON("metadata", map[string]any{}).Optional(),
		// the lists of apikey.ObjectPermission: columns of their own, so that a write to one keeps the other
		field.JSON("vector_stores", []string{}).Optional(),
		field.JSON("files", []string{}).Optional(),
		field.Time("expires_at").Optional().Nillable().SchemaType(precise),
		// nil for a key never blocked or unblocked (LiteLLM shows null)
		field.Bool("blocked").Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable().SchemaType(precise),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now).SchemaType(precise),
		field.String("created_by").MaxRuneLen(255).Default(""),
		field.String("updated_by").MaxRuneLen(255).Default(""),
	}
}

// Indexes of the keys. Their names are the ones the schema had while it was called APIKey, so a
// database made then keeps them.
func (VirtualKey) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("key_alias").Unique().StorageKey("apikey_key_alias"),
		index.Fields("user_id").StorageKey("apikey_user_id"),
		index.Fields("team_id").StorageKey("apikey_team_id"),
	}
}
