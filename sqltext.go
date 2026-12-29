package main

// Reading CREATE INDEX, CREATE VIEW and CREATE TRIGGER statements, as far as
// the checks in schemachange.go need it. sqlTokens is in newtable.go.

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// createStmt is a single, checked CREATE statement.
type createStmt struct {
	SQL  string     // without semicolons and comments behind it
	Rest []sqlToken // the tokens behind the name of the object
}

// at avoids index checks: behind the end there is an empty token.
func (s createStmt) at(i int) sqlToken { return tokenAt(s.Rest, i) }

func tokenAt(tokens []sqlToken, i int) sqlToken {
	if i >= 0 && i < len(tokens) {
		return tokens[i]
	}
	return sqlToken{}
}

// checkCreate returns the statement in text, or an error if the text is not a
// single CREATE statement of this kind in main.
//
// This has to happen before execution: the driver runs all statements of a
// text, and a COMMIT among them would end the protecting transaction.
func checkCreate(kind, text string) (createStmt, error) {
	fail := func(format string, args ...any) (createStmt, error) {
		return createStmt{}, fmt.Errorf(format, args...)
	}
	tokens, err := sqlTokens(text)
	if err != nil {
		return createStmt{}, err
	}
	for _, t := range tokens {
		// SQLite skips a byte order mark and a vertical tab between tokens;
		// sqlTokens does not, and they could hide the END of a trigger. Other
		// control characters are never valid there.
		if c := t.Text[0]; strings.HasPrefix(t.Text, "\uFEFF") || c < ' ' || c == 0x7f {
			return fail("the text contains an invisible character: %q", []rune(t.Text)[0])
		}
	}

	what := strings.ToUpper(kind)
	i := 1
	if kind == kindIndex && tokenAt(tokens, 1).is("UNIQUE") {
		i = 2
	}
	switch {
	case !tokenAt(tokens, 0).is("CREATE"):
		return fail("only a CREATE %s statement can be run here", what)
	case tokenAt(tokens, 1).is("TEMP") || tokenAt(tokens, 1).is("TEMPORARY"):
		return fail("a temporary %s would be gone after closing the program", kind)
	case !tokenAt(tokens, i).is(what):
		return fail("only a CREATE %s statement can be run here", what)
	}

	end, err := statementEnd(kind, tokens)
	if err != nil {
		return createStmt{}, err
	}
	for _, t := range tokens[end:] {
		if t.Text != ";" {
			return fail("only one statement can be run; there is more after the end of the first")
		}
	}
	tokens = tokens[:end]
	last := tokens[end-1]
	stmt := createStmt{SQL: text[:last.Pos+len(last.Text)]}

	name := i + 1
	if tokenAt(tokens, name).is("IF") && tokenAt(tokens, name+1).is("NOT") && tokenAt(tokens, name+2).is("EXISTS") {
		name += 3
	}
	if tokenAt(tokens, name+1).Text == "." {
		if schema := unquote(tokenAt(tokens, name).Text); !strings.EqualFold(schema, "main") {
			return fail("the %s must be in the open database (main), not in %s", kind, schema)
		}
		name += 2
	}
	if name+1 >= len(tokens) {
		return fail("the statement is not complete")
	}
	stmt.Rest = tokens[name+1:]
	return stmt, nil
}

// statementEnd returns the number of tokens in the first statement.
//
// A trigger body contains semicolons. In SQLite's grammar every statement in
// it ends with one, and what follows is either the next statement, which
// starts with a word other than END, or the final END. So the first END
// directly behind a semicolon ends the trigger; that of a CASE is never there.
func statementEnd(kind string, tokens []sqlToken) (int, error) {
	begin := false
	for i, t := range tokens {
		switch {
		case t.Text == ";" && kind != kindTrigger:
			return i, nil
		case t.Text == ";" && !begin:
			return 0, errors.New("a trigger needs BEGIN before its first statement")
		case t.is("BEGIN"):
			begin = true
		case t.is("END") && begin && tokenAt(tokens, i-1).Text == ";":
			return i + 1, nil
		}
	}
	if kind == kindTrigger {
		return 0, errors.New("a trigger must end with a semicolon and END")
	}
	return len(tokens), nil
}

// unquote returns the name that a token stands for.
func unquote(s string) string {
	if len(s) < 2 {
		return s
	}
	switch q := s[:1]; q {
	case `"`, "'", "`":
		return strings.ReplaceAll(s[1:len(s)-1], q+q, q)
	case "[":
		return s[1 : len(s)-1]
	}
	return s
}

// triggerHead is what makes a trigger run.
type triggerHead struct {
	Event string // INSERT, UPDATE or DELETE
	Of    []string
	Table string
}

// triggerHead reads: [BEFORE|AFTER|INSTEAD OF] event [OF column, ...] ON table
func (s createStmt) triggerHead() (triggerHead, error) {
	var h triggerHead
	i := 0
	switch {
	case s.at(0).is("INSTEAD"):
		i = 2
	case s.at(0).is("BEFORE") || s.at(0).is("AFTER"):
		i = 1
	}
	h.Event = strings.ToUpper(s.at(i).Text)
	if h.Event != "INSERT" && h.Event != "UPDATE" && h.Event != "DELETE" {
		return h, errors.New("a trigger needs INSERT, UPDATE or DELETE behind its name")
	}
	i++
	if s.at(i).is("OF") {
		for {
			h.Of = append(h.Of, unquote(s.at(i+1).Text))
			i += 2
			if s.at(i).Text != "," {
				break
			}
		}
	}
	if !s.at(i).is("ON") {
		return h, errors.New("a trigger needs ON and a table behind " + h.Event)
	}
	h.Table = unquote(s.at(i + 1).Text)
	if s.at(i+2).Text == "." {
		h.Table = unquote(s.at(i + 3).Text)
	}
	return h, nil
}

// indexParts returns the table, the indexed expressions without ASC and DESC,
// and the condition of a partial index. SQLite has accepted the statement
// or complained only about the data.
func (s createStmt) indexParts() (table string, terms []string, where string) {
	table = unquote(s.at(1).Text) // behind ON
	slice := func(from, to int) string {
		if from >= to {
			return ""
		}
		last := s.at(to - 1)
		start := s.at(from).Pos
		return s.SQL[start : last.Pos+len(last.Text)]
	}
	depth, start := 1, 3 // behind the opening parenthesis
	for i := start; i < len(s.Rest); i++ {
		t := s.at(i).Text
		if t == ")" {
			depth--
		}
		if depth == 1 && t == "," || depth == 0 {
			end := i
			if prev := s.at(i - 1); prev.is("ASC") || prev.is("DESC") {
				end--
			}
			terms = append(terms, slice(start, end))
			start = i + 1
		}
		if depth == 0 {
			if s.at(i + 1).is("WHERE") {
				where = slice(i+2, len(s.Rest))
			}
			return table, terms, where
		}
		if t == "(" {
			depth++
		}
	}
	return table, terms, where
}

// ---------- stored SQL in the editor ----------

// editableSQL prepares a stored statement for the editor, or says why it
// cannot be edited without damage. The text area cannot hold tabs, control
// characters or invalid UTF-8. Between the tokens they can be replaced; in a
// token they are part of a value or a name.
func editableSQL(text string) (string, error) {
	tokens, err := sqlTokens(text)
	if err != nil {
		return "", fmt.Errorf("this SQL can only be viewed: %w", err)
	}
	var b strings.Builder
	pos := 0
	for _, t := range tokens {
		if strings.ContainsFunc(t.Text, notEditable) {
			return "", errors.New("this SQL can only be viewed: a name or a text in it contains a tab, " +
				"a Windows line ending, a control character or invalid UTF-8")
		}
		editableGap(&b, text[pos:t.Pos])
		b.WriteString(t.Text)
		pos = t.Pos + len(t.Text)
	}
	editableGap(&b, text[pos:])
	if strings.Count(b.String(), "\n") >= areaMaxLines {
		return "", errors.New("this SQL can only be viewed: it has more than " + groupInt(areaMaxLines) + " lines")
	}
	return b.String(), nil
}

// notEditable reports characters that the text area drops or replaces. Invalid
// UTF-8 arrives here as RuneError.
func notEditable(r rune) bool {
	return r != '\n' && unicode.IsControl(r) || r == utf8.RuneError
}

// editableGap writes the spaces and comments between two tokens.
func editableGap(b *strings.Builder, s string) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	const none, line, block = 0, 1, 2
	comment, start := none, 0
	for i, r := range s {
		switch {
		case comment == none && strings.HasPrefix(s[i:], "--"):
			comment = line
		case comment == none && strings.HasPrefix(s[i:], "/*"):
			comment, start = block, i
		case comment == line && r == '\n':
			comment = none
		case comment == block && r == '/' && i >= start+3 && s[i-1] == '*':
			comment = none
		}
		switch {
		case r == '\t':
			b.WriteString("    ")
		case r == '\r' && comment != line:
			b.WriteByte('\n')
		case r == utf8.RuneError:
			b.WriteByte('?')
		case notEditable(r):
			// Also a single CR in a "--" comment: a line break would end
			// the comment, and the rest of it would become SQL.
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
}
