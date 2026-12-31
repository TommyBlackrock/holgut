package domain

// TableRef has an empty schema for names resolved through the search path.
type TableRef struct {
	Schema string `json:"schema"`
	Table  string `json:"table"`
}

// TableStats describes the pre-migration catalog, not a simulated schema.
type TableStats struct {
	Schema              string
	State               string
	Bytes, Rows         *int64
	Dependencies        []Dependency
	DependenciesPartial bool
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
	Line           int    `json:"line,omitempty"`
	Operation      string `json:"operation"`
	Level          string `json:"risk_level"`
	Lock           string `json:"lock_mode"`
	Rewrite        string `json:"rewrite"`
	Statistics     string `json:"statistics"`
	EstimatedBytes *int64 `json:"estimated_bytes"`
	EstimatedRows  *int64 `json:"estimated_rows"`
	// Nil means not checked; an empty slice means no visible dependencies.
	Dependencies        []Dependency `json:"dependencies"`
	DependenciesPartial bool         `json:"dependencies_partial,omitempty"`
	Recommendation      string       `json:"recommendation"`
}
