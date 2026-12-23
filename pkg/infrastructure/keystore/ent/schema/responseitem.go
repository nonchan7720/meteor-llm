package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// ResponseItem is whom an item of a stored response was given to (responseid.Item): of the item it holds
// a keyed hash of its id alone.
type ResponseItem struct {
	ent.Schema
}

// Annotations names the table.
func (ResponseItem) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "response_items"}}
}

// Fields of an item.
func (ResponseItem) Fields() []ent.Field {
	return []ent.Field{
		field.String("item_hash").MaxLen(64).NotEmpty().Immutable(),
		// owner is a user id behind "user:", or a key's hash behind "key:"
		field.String("owner").MaxRuneLen(300).Default("").Immutable(),
		field.String("team_id").MaxRuneLen(255).Default("").Immutable(),
		field.Time("created_at").Default(time.Now).SchemaType(precise),
	}
}

// Indexes of the items.
func (ResponseItem) Indexes() []ent.Index {
	return []ent.Index{index.Fields("item_hash", "owner", "team_id").Unique(), index.Fields("created_at")}
}
