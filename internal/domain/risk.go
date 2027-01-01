package domain

// TableRef has an empty schema for names resolved through the search path.
type TableRef struct {
	Schema string `json:"schema"`
	Table  string `json:"table"`
}

// TableStats describes the pre-migration catalog, not a simulated schema.
type TableStats struct {
	State               string
	Kind                string // empty when no visible relation exists
	IndexTable          string // owning table for an index in this schema
	MissingSchema       bool
	NoUsage             bool
	NoCreate            bool
	OwnsSchema          bool
	NotOwner            bool
	Bytes, Rows         *int64
	Dependencies        []Dependency
	DependenciesPartial bool
}

// ObjectCheck is a name and access diagnostic, not proof that SQL will execute.
type ObjectCheck struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Planned bool   `json:"planned,omitempty"`
}

// Dependency identifies an object directly referencing the target table.
// For foreign_key, Name is the referencing table and Constraint is its FK.
type Dependency struct {
	Kind       string `json:"kind"`
	Schema     string `json:"schema"`
	Name       string `json:"name"`
	Constraint string `json:"constraint,omitempty"`
}

// OperationRisk is advisory. A nil estimate is different from zero.
type OperationRisk struct {
	TableRef
	Line           int          `json:"line,omitempty"`
	Operation      string       `json:"operation"`
	Guard          string       `json:"guard,omitempty"`
	IndexName      string       `json:"index_name,omitempty"`
	ObjectCheck    *ObjectCheck `json:"object_check,omitempty"`
	Level          string       `json:"risk_level"`
	Lock           string       `json:"lock_mode"`
	Rewrite        string       `json:"rewrite"`
	Statistics     string       `json:"statistics"`
	EstimatedBytes *int64       `json:"estimated_bytes"`
	EstimatedRows  *int64       `json:"estimated_rows"`
	// Nil means not checked; an empty slice means no visible dependencies.
	Dependencies        []Dependency `json:"dependencies"`
	DependenciesPartial bool         `json:"dependencies_partial,omitempty"`
	Recommendation      string       `json:"recommendation"`
}
