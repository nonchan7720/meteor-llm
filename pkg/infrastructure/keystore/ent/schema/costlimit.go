package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// CostLimit is the budget of a cost scope (a cost key and its value), or the default of every value
// of a key (value "").
type CostLimit struct {
	ent.Schema
}

// Annotations names the table.
func (CostLimit) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "cost_limits"}}
}

// Fields of a limit.
func (CostLimit) Fields() []ent.Field {
	return []ent.Field{
		field.String("cost_key").MaxLen(255).NotEmpty(),
		field.String("cost_value").MaxRuneLen(255).Default(""),
		field.Float("max_budget"),
		field.String("budget_duration").MaxLen(64).Default(""),
		field.Time("created_at").Default(time.Now).Immutable().SchemaType(precise),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now).SchemaType(precise),
	}
}

// Indexes of the limits.
func (CostLimit) Indexes() []ent.Index {
	return []ent.Index{index.Fields("cost_key", "cost_value").Unique()}
}

// CostSpend is what a cost scope spent since its last reset.
type CostSpend struct {
	ent.Schema
}

// Annotations names the table.
func (CostSpend) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "cost_spends"}}
}

// Fields of a spend.
func (CostSpend) Fields() []ent.Field {
	return []ent.Field{
		field.String("cost_key").MaxLen(255).NotEmpty(),
		field.String("cost_value").MaxRuneLen(255).NotEmpty(),
		field.Float("spend").Default(0),
		field.Time("reset_at").Optional().Nillable().SchemaType(precise),
		// cleared_at is when the spend was last reset by hand: what was spent before is not added
		field.Time("cleared_at").Optional().Nillable().SchemaType(precise),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now).SchemaType(precise),
	}
}

// Indexes of the spends.
func (CostSpend) Indexes() []ent.Index {
	return []ent.Index{index.Fields("cost_key", "cost_value").Unique()}
}

// CostBatch is a batch of spends applied (spend.Batch), kept to apply it once however often a queue
// delivers it.
type CostBatch struct {
	ent.Schema
}

// Annotations names the table.
func (CostBatch) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "cost_batches"}}
}

// Fields of a batch.
func (CostBatch) Fields() []ent.Field {
	return []ent.Field{
		field.String("batch_id").MaxLen(64).NotEmpty().Unique().Immutable(),
		field.Time("applied_at").Default(time.Now).Immutable().SchemaType(precise),
	}
}

// Indexes of the batches.
func (CostBatch) Indexes() []ent.Index {
	return []ent.Index{index.Fields("applied_at")}
}
