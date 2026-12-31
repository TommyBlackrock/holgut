package sqlsafety

// ALTER TABLE [IF EXISTS] [ONLY] [schema.]name [*] action [, ...].
// Skip nested expressions so commas in types and defaults do not start actions.
func (s statement) checkAlter(report Report) {
	i := 2
	if s[i:].starts("IF", "EXISTS") {
		i += 2
	}
	if s.at(i) == "ONLY" {
		i++
	}
	i++ // table
	for s.at(i) == "." {
		i += 2
	}
	if s.at(i) == "*" {
		i++
	}
	if i < len(s) {
		s[i:].eachAction(func(action statement) { action.checkAction(report) })
	}
}

func (s statement) eachAction(visit func(statement)) {
	i := 0
	for i < len(s) {
		start := i
		for i < len(s) && s[i].Text != "," {
			if s[i].Text == "(" {
				i = s.groupEnd(i)
				if i == len(s) {
					break
				}
			}
			i++
		}
		if i > start {
			visit(s[start:i])
		}
		i++
	}
}

func (s statement) checkAction(report Report) {
	switch s[0].Text {
	case "DROP":
		switch s.at(1) {
		case "CONSTRAINT", "EXPRESSION", "":
			return
		}
		report(s[0], dropColumn, warnings[dropColumn])
	case "ALTER":
		i := 1
		if s.at(i) == "COLUMN" {
			i++
		}
		i++ // column
		if i >= len(s) || s.at(1) == "CONSTRAINT" {
			return
		}
		switch {
		case s.at(i) == "TYPE", s[i:].starts("SET", "DATA", "TYPE"):
			report(s[i], alterType, warnings[alterType])
		case s[i:].starts("SET", "NOT", "NULL"):
			report(s[i], notNull, warnings[notNull])
		}
	case "ADD":
		if s.at(1) == "CONSTRAINT" || s.at(1) == "CHECK" {
			return
		}
		for i := 1; i < len(s); i++ {
			if s.at(i) == "(" {
				i = s.groupEnd(i)
			} else if s[i:].starts("NOT", "NULL") {
				report(s[i], notNull, warnings[notNull])
				return
			}
		}
	}
}
