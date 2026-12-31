package main

// sqliteditor: a keyboard-driven terminal editor for SQLite tables.
//
// File layout:
//   main.go     types, model, command-line options, start-up
//   update.go   key handling and state changes (Bubble Tea Update)
//   view.go     layout and rendering (Bubble Tea View)
//   theme.go    colour palettes, styles and glyph sets
//   text.go     width-safe text helpers and the dialog overlay
//   database.go opening the file; SQL for listing, loading and editing
//   value.go    SQLite values: storage classes, display text, typed input
//   ddl.go      DDL from sqlite_schema, and saving it
//   export.go   CSV export
//   objects.go  indexes, triggers and views: list entries, keys, deleting
//   sqledit.go  SQL editor for views, triggers and indexes
//   newindex.go form for a new index
//   schemachange.go  checks and runs a change of the schema
//   sqltext.go  reads the parts of a CREATE statement
//
// Design decisions are recorded in DESIGN.md.

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

//go:embed VERSION
var versionFile string

var version = strings.TrimSpace(versionFile)

const pageSize = 100

// Object kinds, as reported by PRAGMA table_list, or by sqlite_schema for
// indexes and triggers.
const (
	kindTable   = "table"
	kindView    = "view"
	kindVirtual = "virtual"
	kindShadow  = "shadow" // storage tables behind a virtual table
	kindIndex   = "index"
	kindTrigger = "trigger"
)

type tableRef struct {
	Name         string
	Kind         string
	Parent       string // table of an index, table or view of a trigger
	WithoutRowid bool
	Rows         int64  // -1 = unknown (time limit reached, or not readable)
	Size         string // including indexes; empty = unknown
}

// Display is the name made safe for drawing. Names come from the database
// file and can contain any character, including escape sequences.
func (t tableRef) Display() string { return clean(t.Name) }

// tag marks everything that is not an ordinary table in the table list. It
// stands behind the name, or before the names of indexes and triggers.
func (t tableRef) tag() string {
	switch t.Kind {
	case kindView:
		return " vw"
	case kindVirtual:
		return " vt"
	case kindShadow:
		return " sh"
	case kindIndex:
		return "ix "
	case kindTrigger:
		return "tr "
	}
	return ""
}

type colInfo struct {
	Name     string
	Type     string // declared type as written in the schema; may be empty
	Auto     bool   // has a default, or is the rowid alias
	ReadOnly bool   // generated column
	Numeric  bool   // every non-NULL value on the current page is a number
}

func (c colInfo) typeDisplay() string {
	if c.Type == "" {
		return "no type"
	}
	return clean(c.Type)
}

func (c colInfo) blob() bool { return strings.Contains(strings.ToUpper(c.Type), "BLOB") }

// row is one table row. Rowid is only valid when HasRowid is set.
type row struct {
	HasRowid bool
	Rowid    int64
	Cells    []cell
}

type focusPane int

const (
	focusTables focusPane = iota
	focusGrid
)

type dialogKind int

const (
	dlgNone dialogKind = iota
	dlgEdit
	dlgInsert
	dlgConfirm
	dlgSearch
	dlgHelp
	dlgDDL
	dlgSave
	dlgMultiline // multiline.go
	dlgBlob      // blob.go
	dlgNewTable  // newtable.go
	dlgNewIndex  // newindex.go
	dlgSQL       // sqledit.go
	dlgDrop      // objects.go
	dlgStats     // stats.go
	dlgExport    // export.go
)

type statusKind int

const (
	stInfo statusKind = iota
	stOk
	stErr
)

type model struct {
	db       *sql.DB
	path     string
	readonly bool // --readonly
	width    int
	height   int
	err      error // fatal error while opening, printed after exit

	status     string
	statusKind statusKind
	loading    bool
	quitting   bool // Ctrl+C was pressed; waiting for a change to stop
	keySeq     int  // counts key presses, see clipMsg

	zebra bool

	dbName        string
	dbSize        string
	sqliteVersion string

	// table pane
	focus       focusPane
	tables      []tableRef
	tableCursor int // index into visibleTables()
	tableOff    int
	filtering   bool
	filterInput textinput.Model
	dirty       bool // rows changed since the last refresh of the list

	hideChildren bool // indexes and triggers are not listed

	// grid pane
	loaded bool // cols and rows belong to cur
	cur    tableRef
	cols   []colInfo
	pk     []string
	rows   []row
	rowCur int
	colCur int
	rowOff int
	colOff int
	page   int
	total  int
	search string

	// dialogs
	dialog      dialogKind
	helpRow     int // first visible line of the help
	input       textinput.Model
	searchInput textinput.Model
	form        []textinput.Model
	formCols    []int
	formIdx     int

	// DDL dialog and save dialog
	ddlRef      tableRef
	ddlLines    []string
	ddlRow      int // first visible line
	ddlCol      int // horizontal scroll in cells
	saveInput   textinput.Model
	saveConfirm bool // file exists: waiting for y/n

	// features with their own files
	sort     sortOrder      // sort.go
	multi    multilineState // multiline.go
	blobDlg  blobState      // blob.go
	newTable newTableState  // newtable.go
	newIndex newIndexState  // newindex.go
	sqlDlg   sqlEditState   // sqledit.go
	dropObj  schemaObject   // objects.go: waiting for y/n

	cancel context.CancelFunc // stops the running schema change, preview or export
	stats  statsState         // stats.go
	export exportState        // export.go
}

type openedMsg struct {
	DB      *sql.DB
	Tables  []tableRef
	DBName  string
	DBSize  string
	Version string
	Err     error
}

type ddlMsg struct {
	Ref  tableRef
	Text string
	Err  error
}

type savedMsg struct {
	Path string
	Err  error
}

type tableLoadedMsg struct {
	Ref    tableRef
	Cols   []colInfo
	PK     []string
	Rows   []row
	Page   int
	Search string
	Sort   sortOrder // as applied
	Total  int
	Err    error
}

type opDoneMsg struct {
	Info string
	Err  error
}

type options struct {
	path     string
	theme    string
	readonly bool
	ascii    bool
	noZebra  bool
}

const usage = `sqliteditor - terminal editor for SQLite tables

Usage:
  sqliteditor [options] file.db

Options:
  --readonly                open the file read-only; all changes are refused
  --theme auto|dark|light   colour theme (default auto, or $SQLITEDITOR_THEME)
  --ascii                   draw borders and markers with ASCII only
  --no-zebra                start without zebra striping (toggle with z)
  -v, --version             print version and exit
  -h, --help                show this help

The file must exist; sqliteditor does not create databases.
`

// parseArgs accepts options before or after the file name.
func parseArgs(args []string) (options, error) {
	o := options{theme: os.Getenv("SQLITEDITOR_THEME")}
	if o.theme == "" {
		o.theme = "auto"
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-v" || a == "--version":
			fmt.Println("sqliteditor", version)
			os.Exit(0)
		case a == "-h" || a == "--help":
			fmt.Print(usage)
			os.Exit(0)
		case a == "--readonly":
			o.readonly = true
		case a == "--ascii":
			o.ascii = true
		case a == "--no-zebra":
			o.noZebra = true
		case a == "--theme" || a == "-t":
			if i+1 >= len(args) {
				return o, fmt.Errorf("%s needs a value: auto, dark or light", a)
			}
			i++
			o.theme = args[i]
		case strings.HasPrefix(a, "--theme="):
			o.theme = strings.TrimPrefix(a, "--theme=")
		case strings.HasPrefix(a, "-"):
			return o, fmt.Errorf("unknown option %s (see --help)", a)
		default:
			if o.path != "" {
				return o, fmt.Errorf("more than one database file given")
			}
			o.path = a
		}
	}
	switch strings.ToLower(o.theme) {
	case "auto", "dark", "light":
	default:
		return o, fmt.Errorf("invalid theme %q: use auto, dark or light", o.theme)
	}
	if o.path == "" {
		return o, fmt.Errorf("no database file given (see --help)")
	}
	return o, nil
}

func main() {
	opts, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(2)
	}

	if opts.ascii {
		gl = asciiGlyphs
	}
	// Resolve the theme before Bubble Tea takes over the terminal, because
	// "auto" may query the terminal for its background colour.
	st = newStyles(resolveTheme(opts.theme))

	m := model{
		path:     opts.path,
		readonly: opts.readonly,
		zebra:    !opts.noZebra,
		loading:  true,
		status:   "Opening...",
	}
	// No length limit on cell input: a limit would silently cut long values.
	m.input = newInput(0, "")
	m.searchInput = newInput(200, "text to find in any column")
	m.filterInput = newInput(100, "filter tables")
	m.saveInput = newInput(0, "file name")

	final, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	fm, ok := final.(model)
	if ok && fm.err != nil {
		fmt.Fprintln(os.Stderr, "error:", clean(fm.err.Error()))
		os.Exit(1)
	}
	// Close waits for running statements, so skip it when quitting during
	// one; SQLite rolls back an unfinished change by itself.
	if ok && fm.db != nil && !fm.loading {
		fm.db.Close()
	}
}

// newInput creates a text input styled with the active theme.
func newInput(limit int, placeholder string) textinput.Model {
	ti := textinput.New()
	ti.CharLimit = limit
	ti.Placeholder = placeholder
	ti.Prompt = ""
	restyleInput(&ti)
	return ti
}

func restyleInput(ti *textinput.Model) {
	ti.TextStyle = st.inputText
	ti.PlaceholderStyle = st.faint
	ti.Cursor.Style = st.accent
}

func (m model) Init() tea.Cmd {
	return openFile(m.path, m.readonly)
}

func (m model) reload() tea.Cmd {
	return loadTable(m.db, m.cur, m.page, m.search, m.sort)
}

// readOnlyReason says why the open table cannot be changed, or returns "".
func (m model) readOnlyReason() string {
	switch {
	case m.readonly:
		return "read-only (--readonly)"
	case m.cur.Kind == kindView:
		return "read-only (view)"
	case m.cur.Kind == kindVirtual:
		return "read-only (virtual table)"
	case m.cur.Kind == kindShadow:
		return "read-only (shadow table)"
	}
	return ""
}

func (m model) totalPages() int {
	if m.total == 0 {
		return 1
	}
	return (m.total + pageSize - 1) / pageSize
}

// ---------- small helpers ----------

func formatCount(t tableRef) string {
	if t.child() {
		return ""
	}
	if t.Rows < 0 {
		return "?"
	}
	return groupInt(t.Rows)
}

func groupInt(n int64) string {
	s := fmt.Sprintf("%d", n)
	var out []byte
	for i := 0; i < len(s); i++ {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, s[i])
	}
	return string(out)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
