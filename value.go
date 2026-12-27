package main

// SQLite values.
//
// In SQLite the type belongs to the value, not to the column, so every cell
// carries its own storage class. See DESIGN.md, "Types".

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// cell is one value. Class is the result of typeof(): null, integer, real,
// text or blob. Raw is int64, float64, string or nil. For a blob it is only
// set in primary key columns ([]byte); BlobLen and BlobHead describe it.
type cell struct {
	Class    string
	Raw      any
	BlobLen  int64
	BlobHead string // first bytes as upper-case hex
}

const blobHeadBytes = 8

func (c cell) null() bool   { return c.Class == "null" }
func (c cell) blob() bool   { return c.Class == "blob" }
func (c cell) number() bool { return c.Class == "integer" || c.Class == "real" }

// text is the value as shown in the grid and in the edit dialog.
func (c cell) text() string {
	switch c.Class {
	case "null":
		return "NULL"
	case "blob":
		s := fmt.Sprintf("BLOB %s B", groupInt(c.BlobLen))
		if c.BlobHead != "" {
			s += ": " + c.BlobHead
			if c.BlobLen > blobHeadBytes {
				s += "..."
			}
		}
		return s
	}
	return plainText(c.Raw)
}

func plainText(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return formatReal(v)
	case string:
		return v
	case []byte:
		return string(v)
	}
	return fmt.Sprint(v)
}

// formatReal writes the shortest text that reads back as the same number.
// It always contains a decimal point or an exponent, so that a real is
// distinguishable from an integer.
func formatReal(f float64) string {
	if a := math.Abs(f); a != 0 && (a < 1e-5 || a >= 1e15) {
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

var (
	integerRe = regexp.MustCompile(`^[+-]?[0-9]+$`)
	realRe    = regexp.MustCompile(`^[+-]?([0-9]+\.?[0-9]*|\.[0-9]+)([eE][+-]?[0-9]+)?$`)
)

// parseNumber returns int64 or float64 when s is a number literal.
func parseNumber(s string) (any, bool) {
	if integerRe.MatchString(s) {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n, true
		}
		return nil, false // too large for SQLite's 64-bit integer
	}
	if realRe.MatchString(s) {
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f, true
		}
	}
	return nil, false
}

// typedInput converts typed text to the value that is bound in SQL.
//
// The column's affinity then does its usual conversion inside SQLite. The
// class of the old value only matters where affinity does nothing: in
// columns without a type (or ANY in a STRICT table).
func typedInput(s, oldClass string, c colInfo) any {
	switch oldClass {
	case "text":
		return s
	case "integer", "real":
		n, ok := parseNumber(s)
		if !ok {
			return s
		}
		if i, isInt := n.(int64); isInt && oldClass == "real" {
			if f := float64(i); math.Abs(f) < 1<<53 {
				return f
			}
		}
		return n
	}
	// New row, or the old value is NULL. In a column without a type, text
	// that is exactly how a number is written becomes a number; "007" or
	// "+43" stays text.
	if c.Type == "" || strings.EqualFold(c.Type, "ANY") {
		if n, ok := parseNumber(s); ok && plainText(n) == s {
			return n
		}
	}
	return s
}
