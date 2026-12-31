package engine

import "github.com/TommyBlackrock/holgut/internal/domain"

// Creation uses the current schema, but existing names can be shadowed or
// revealed by earlier DDL. Fetch all candidates in the one preview snapshot.
func targetSchemas(r domain.OperationRisk, h History) []string {
	if r.Schema != "" {
		return []string{r.Schema}
	}
	if r.Operation == "CREATE TABLE" {
		return []string{h.Schema}
	}
	return h.SearchPath
}

func previewNames(pending []domain.Migration, h History) []domain.TableRef {
	var names []domain.TableRef
	seen := make(map[domain.TableRef]bool)
	add := func(ref domain.TableRef) {
		if !seen[ref] {
			seen[ref] = true
			names = append(names, ref)
		}
	}
	for _, m := range pending {
		for _, r := range m.UpRisks {
			if r.Table == "" {
				continue
			}
			for _, schema := range targetSchemas(r, h) {
				add(domain.TableRef{Schema: schema, Table: r.Table})
				if r.IndexName != "" {
					add(domain.TableRef{Schema: schema, Table: r.IndexName})
				}
			}
		}
	}
	return names
}

// Project names only. Never attach estimates or dependencies from a dropped
// relation to a new object with the same name.
type previewObjects struct {
	catalog map[domain.TableRef]domain.TableStats
	changes map[domain.TableRef]domain.TableStats
	indexes map[domain.TableRef][]domain.TableRef
}

func newPreviewObjects(stats map[domain.TableRef]domain.TableStats) *previewObjects {
	p := &previewObjects{
		catalog: stats,
		changes: make(map[domain.TableRef]domain.TableStats),
		indexes: make(map[domain.TableRef][]domain.TableRef),
	}
	for name, s := range stats {
		if s.IndexTable != "" {
			owner := domain.TableRef{Schema: name.Schema, Table: s.IndexTable}
			p.indexes[owner] = append(p.indexes[owner], name)
		}
	}
	return p
}

func (p *previewObjects) get(ref domain.TableRef) (domain.TableStats, bool) {
	if s, ok := p.changes[ref]; ok {
		return s, true
	}
	return p.catalog[ref], false
}

func (p *previewObjects) resolve(r domain.OperationRisk, h History) (domain.TableRef, domain.TableStats, bool) {
	planned := false
	for _, schema := range targetSchemas(r, h) {
		ref := domain.TableRef{Schema: schema, Table: r.Table}
		s, changed := p.get(ref)
		planned = planned || changed
		if r.Schema != "" || r.Operation == "CREATE TABLE" || s.Kind != "" {
			return ref, s, planned
		}
	}
	return r.TableRef, domain.TableStats{State: "not_visible"}, planned
}

func (p *previewObjects) set(ref domain.TableRef, kind string) {
	s := p.catalog[ref]
	p.changes[ref] = domain.TableStats{
		Kind: kind, State: "planned", NoCreate: s.NoCreate, OwnsSchema: s.OwnsSchema,
	}
}

func (p *previewObjects) check(r domain.OperationRisk, s domain.TableStats, planned bool) *domain.ObjectCheck {
	create := r.Operation == "CREATE TABLE"
	index := r.Operation == "CREATE INDEX" || r.Operation == "CREATE INDEX CONCURRENTLY"
	if !create && !index && r.Operation != "ALTER TABLE" && r.Operation != "DROP TABLE" {
		return nil
	}
	result := func(status, message string) *domain.ObjectCheck {
		return &domain.ObjectCheck{Status: status, Message: message, Planned: planned}
	}
	if s.NoUsage {
		if create && !s.NoCreate {
			return result("unknown", "Schema USAGE is missing; name availability was not checked.")
		}
		return result("permission_denied", "Missing USAGE on the target schema.")
	}
	if create {
		return p.checkCreate(r, s, planned)
	}
	if s.Kind == "" {
		if r.Guard == "IF EXISTS" {
			return result("guarded", "IF EXISTS covers the missing target.")
		}
		if s.MissingSchema {
			return result("missing_schema", "The target schema does not exist.")
		}
		return result("missing", "No target relation found in the specified schema or effective search path.")
	}
	indexableView := index && s.Kind == "materialized_view"
	if s.Kind != "table" && !indexableView {
		return result("wrong_kind", "A relation exists but is not the expected target type.")
	}
	canDropAsSchemaOwner := r.Operation == "DROP TABLE" && s.OwnsSchema
	if s.NotOwner && !canDropAsSchemaOwner {
		return result("permission_denied", "The current role lacks ownership of the target relation.")
	}
	if index {
		return p.checkCreate(r, s, planned)
	}
	if r.Operation == "DROP TABLE" {
		p.set(r.TableRef, "")
		for _, name := range p.indexes[r.TableRef] {
			p.set(name, "")
		}
		delete(p.indexes, r.TableRef)
	}
	return result("present", "Target table found.")
}

func (p *previewObjects) checkCreate(r domain.OperationRisk, s domain.TableStats, planned bool) *domain.ObjectCheck {
	c := &domain.ObjectCheck{Planned: planned}
	switch {
	case s.MissingSchema:
		c.Status, c.Message = "missing_schema", "The target schema does not exist."
		return c
	case s.NoCreate:
		c.Status, c.Message = "permission_denied", "Missing CREATE on the target schema."
		return c
	}
	ref, kind := r.TableRef, "table"
	if r.Operation != "CREATE TABLE" {
		if r.IndexName == "" {
			c.Status, c.Message = "present", "Index target found; no explicit index name was checked."
			return c
		}
		ref.Table, kind = r.IndexName, "index"
		existing, changed := p.get(ref)
		s = existing
		c.Planned = c.Planned || changed
	}
	if s.Kind != "" {
		if r.Guard == "IF NOT EXISTS" {
			c.Status, c.Message = "guarded", "Name already in use; IF NOT EXISTS does not verify the existing definition."
		} else {
			c.Status, c.Message = "name_taken", "Another relation already uses this name in the target schema."
		}
		return c
	}
	p.set(ref, kind)
	if kind == "index" {
		p.indexes[r.TableRef] = append(p.indexes[r.TableRef], ref)
	}
	c.Status, c.Message = "available", "Name available in the target schema."
	return c
}
