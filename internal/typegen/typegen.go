// Package typegen writes zod schemas of a database schema's tables, views and functions, for
// the TypeScript SDK: createClient(...).from('todos', todosRow) and rpc(addTodoFunction, ...).
package typegen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Column is a column as the generator needs it.
type Column struct {
	Name string
	// TypeName is the Postgres type, or the element type of an array, after domains are
	// resolved, such as int4 or text.
	TypeName string
	IsArray  bool
	// EnumValues lists the labels of an enum type, in order; empty for other types.
	EnumValues []string
	Nullable   bool
}

// Relation is a table or view with its columns in order.
type Relation struct {
	Name    string
	IsView  bool
	Columns []Column
}

// Read describes the tables and views of schema.
func Read(ctx context.Context, pool *pgxpool.Pool, schema string) ([]Relation, error) {
	rows, err := pool.Query(ctx, `
		WITH described AS (
		    SELECT relation.relname,
		           relation.relkind,
		           attribute.attname,
		           attribute.attnum,
		           attribute.attnotnull,
		           attribute.atttypid
		    FROM pg_catalog.pg_class AS relation
		    JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		    JOIN pg_catalog.pg_attribute AS attribute ON attribute.attrelid = relation.oid
		    WHERE namespace.nspname = $1
		      AND relation.relkind IN ('r', 'p', 'v', 'm', 'f')
		      AND attribute.attnum > 0
		      AND NOT attribute.attisdropped
		)
		SELECT described.relname,
		       described.relkind IN ('v', 'm'),
		       described.attname,
		       described.attnotnull,`+typeColumns+`
		FROM described`+resolvedTypes("described.atttypid")+`
		ORDER BY described.relname, described.attnum`,
		schema,
	)
	if err != nil {
		return nil, fmt.Errorf("describe schema: %w", err)
	}
	var relations []Relation
	for rows.Next() {
		var (
			relationName string
			isView       bool
			column       Column
			notNull      bool
		)
		err := rows.Scan(&relationName, &isView, &column.Name, &notNull, &column.TypeName, &column.IsArray, &column.EnumValues)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("describe schema: %w", err)
		}
		// Postgres does not track NOT NULL through views: their columns may always be null.
		column.Nullable = !notNull || isView
		if len(relations) == 0 || relations[len(relations)-1].Name != relationName {
			relations = append(relations, Relation{Name: relationName, IsView: isView})
		}
		last := &relations[len(relations)-1]
		last.Columns = append(last.Columns, column)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("describe schema: %w", err)
	}
	return relations, nil
}

// ErrNameClash reports two relations, or two functions, that would get the same TypeScript name.
var ErrNameClash = errors.New("two tables, views or functions get the same TypeScript name")

var (
	identifierPattern = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)
	wordSeparator     = regexp.MustCompile(`[^A-Za-z0-9]+`)
)

// numberTypes come out of the rest API as JSON numbers, which hold them exactly.
var numberTypes = []string{"int2", "int4", "float4", "float8", "oid"}

// exactTypes come out of the rest API and Realtime as JSON strings holding every digit: a
// JavaScript number would round them.
var exactTypes = []string{"int8", "numeric"}

// exactMarker follows the schema of an exact number while the module is written, so that Render
// can explain the first one where it appears. Names are written as JSON strings, which never
// hold a raw NUL, so the marker cannot come from the schema.
const exactMarker = "\x00"

// exactExplanation is written once, above the first field or result holding an exact number.
var exactExplanation = []string{
	"// numeric and bigint values arrive as strings holding every digit, as the rest API and",
	"// Realtime send them: a JavaScript number would round amounts, and bigint keys beyond",
	"// 2^53. Compute with a decimal library, or in SQL.",
}

func zodType(column Column) string {
	var schema string
	switch {
	case len(column.EnumValues) > 0:
		labels := make([]string, len(column.EnumValues))
		for index, label := range column.EnumValues {
			labels[index] = quote(label)
		}
		schema = "z.enum([" + strings.Join(labels, ", ") + "])"
	case slices.Contains(exactTypes, column.TypeName):
		schema = "z.string()" + exactMarker
	case slices.Contains(numberTypes, column.TypeName):
		schema = "z.number()"
	case column.TypeName == "bool":
		schema = "z.boolean()"
	case column.TypeName == "json" || column.TypeName == "jsonb":
		schema = "z.json()"
	default:
		// Dates, UUIDs, text and every other type arrive as JSON strings.
		schema = "z.string()"
	}
	if column.IsArray {
		schema = "z.array(" + schema + ")"
	}
	if column.Nullable {
		schema += ".nullable()"
	}
	return schema
}

// quote writes a JavaScript string literal; a JSON string is one.
func quote(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		// A string always encodes.
		panic(err)
	}
	return string(encoded)
}

func propertyName(name string) string {
	if identifierPattern.MatchString(name) {
		return name
	}
	return quote(name)
}

// typeName turns notes_archive into NotesArchive; names starting with a digit get a prefix.
func typeName(relation string) string {
	var builder strings.Builder
	for _, word := range wordSeparator.Split(relation, -1) {
		if word == "" {
			continue
		}
		runes := []rune(word)
		builder.WriteRune(unicode.ToUpper(runes[0]))
		builder.WriteString(string(runes[1:]))
	}
	name := builder.String()
	if name == "" || unicode.IsDigit([]rune(name)[0]) {
		name = "Table" + name
	}
	return name
}

func schemaName(relation string) string {
	name := []rune(typeName(relation))
	name[0] = unicode.ToLower(name[0])
	return string(name) + "Row"
}

// Render writes a TypeScript module with one zod schema and one type per relation, then one
// definition per function name, for baseveo.rpc. Versions of a function come in a row.
func Render(schema string, relations []Relation, functions []Function) (string, error) {
	var builder strings.Builder
	builder.WriteString("// Generated by `baseveo gen types` from the " + schema + " schema. Do not edit: run the\n")
	builder.WriteString("// command again after a migration.\n")
	builder.WriteString("import { z } from 'zod';\n")

	seen := map[string]string{}
	for _, relation := range relations {
		constant := schemaName(relation.Name)
		if other, clash := seen[constant]; clash {
			return "", fmt.Errorf("%w: %q and %q both give %s", ErrNameClash, other, relation.Name, constant)
		}
		seen[constant] = relation.Name

		kind := "table"
		if relation.IsView {
			kind = "view"
		}
		fmt.Fprintf(&builder, "\n/** A row of the %s %s. */\n", kind, quote(relation.Name))
		fmt.Fprintf(&builder, "export const %s = z.object({\n", constant)
		for _, column := range relation.Columns {
			fmt.Fprintf(&builder, "  %s: %s,\n", propertyName(column.Name), zodType(column))
		}
		builder.WriteString("});\n")
		fmt.Fprintf(&builder, "export type %sRow = z.output<typeof %s>;\n", typeName(relation.Name), constant)
	}

	for start := 0; start < len(functions); {
		end := start + 1
		for end < len(functions) && functions[end].Name == functions[start].Name {
			end++
		}
		name := functions[start].Name
		constant := functionConstant(name)
		if other, clash := seen[constant]; clash {
			return "", fmt.Errorf("%w: %q and %q both give %s", ErrNameClash, other, name, constant)
		}
		seen[constant] = name
		renderFunction(&builder, functions[start:end])
		start = end
	}
	return explainExactNumbers(builder.String()), nil
}

// explainExactNumbers writes the explanation of exact numbers above the first line that holds
// one, indented as that line, and takes the markers out.
func explainExactNumbers(module string) string {
	lines := strings.Split(module, "\n")
	for index, line := range lines {
		if !strings.Contains(line, exactMarker) {
			continue
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " "))]
		explanation := make([]string, len(exactExplanation))
		for position, text := range exactExplanation {
			explanation[position] = indent + text
		}
		lines = slices.Insert(lines, index, explanation...)
		break
	}
	return strings.ReplaceAll(strings.Join(lines, "\n"), exactMarker, "")
}
