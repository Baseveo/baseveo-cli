package typegen

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ReturnKind says how the rest API returns the result of a function.
type ReturnKind int

const (
	// ReturnUnknown is a result the generator cannot describe, such as a bare record.
	ReturnUnknown ReturnKind = iota
	// ReturnVoid comes back as null.
	ReturnVoid
	// ReturnScalar is a single value, described by Result.Scalar.
	ReturnScalar
	// ReturnRow is a row of the table or view Result.Relation of the same schema.
	ReturnRow
	// ReturnRecord is an object with the OUT or TABLE columns of the function, in Result.Fields.
	ReturnRecord
)

// Result is what one call of a function gives, before a set makes it an array.
type Result struct {
	Kind     ReturnKind
	Scalar   Column
	Relation string
	Fields   []Column
}

// Argument is an input of a function, passed by name.
type Argument struct {
	Column
	// Optional arguments have a default value.
	Optional bool
}

// Function is one version of a function the rest API can call. Overloaded functions give one
// Function per version, with the same name.
type Function struct {
	Name       string
	Arguments  []Argument
	ReturnsSet bool
	Result     Result
}

// withoutDomains writes a subquery giving the type expression names once its domains, at any
// depth, are replaced by their base type. expression is a catalog column, never a request value.
func withoutDomains(expression string) string {
	return `(WITH RECURSIVE chain(type_oid, depth) AS (
		    SELECT ` + expression + `, 0
		    UNION ALL
		    SELECT domain_type.typbasetype, chain.depth + 1
		    FROM chain
		    JOIN pg_catalog.pg_type AS domain_type ON domain_type.oid = chain.type_oid
		    WHERE domain_type.typtype = 'd'
		) SELECT type_oid FROM chain ORDER BY depth DESC LIMIT 1)`
}

// resolvedTypes joins base, the type whose oid is in declared once its domains are resolved,
// and element, the element type of base when it is an array, its domains resolved too: an
// array of a domain over numeric gives numeric.
func resolvedTypes(declared string) string {
	return `
		JOIN pg_catalog.pg_type AS base ON base.oid = ` + withoutDomains(declared) + `
		LEFT JOIN pg_catalog.pg_type AS element ON base.typcategory = 'A' AND element.oid = ` + withoutDomains("base.typelem")
}

// typeColumns reads, from the base and element types that resolvedTypes joins, the columns the
// generator needs, in this order: type name, is array, enum labels.
var typeColumns = `
       coalesce(element.typname, base.typname)::text,
       element.oid IS NOT NULL,
       ARRAY(
           SELECT label.enumlabel::text
           FROM pg_catalog.pg_enum AS label
           WHERE label.enumtypid = coalesce(element.oid, base.oid)
           ORDER BY label.enumsortorder
       )`

// callableFunctions keeps the functions the rest API exposes in schema $1, from pg_proc
// joined to pg_namespace: the same rules as baseveo-rest, which leaves out procedures,
// aggregates and Postgres-internal functions.
const callableFunctions = `
WHERE namespace.nspname = $1
  AND function.prokind = 'f'
  AND function.prorettype NOT IN ('pg_catalog.trigger'::regtype::oid, 'pg_catalog.event_trigger'::regtype::oid, 'pg_catalog.internal'::regtype::oid)
  AND NOT 'pg_catalog.internal'::regtype::oid = ANY(function.proargtypes::oid[])`

type functionHeader struct {
	oid           int64
	variadic      bool
	defaultsCount int
	returnsRecord bool
	function      Function
}

type parameter struct {
	name string
	mode string
	Column
}

// ReadFunctions describes the functions of schema that the rest API can call. Versions it
// cannot call with named arguments (variadic, or with an unnamed input) are left out.
func ReadFunctions(ctx context.Context, pool *pgxpool.Pool, schema string) ([]Function, error) {
	headers, err := readFunctionHeaders(ctx, pool, schema)
	if err != nil {
		return nil, err
	}
	parameters, err := readParameters(ctx, pool, schema)
	if err != nil {
		return nil, err
	}

	var functions []Function
	for _, header := range headers {
		function, callable := complete(header, parameters[header.oid])
		if callable {
			functions = append(functions, function)
		}
	}
	return functions, nil
}

func readFunctionHeaders(ctx context.Context, pool *pgxpool.Pool, schema string) ([]functionHeader, error) {
	rows, err := pool.Query(ctx, `
		SELECT function.oid::int8,
		       function.proname::text,
		       function.proretset,
		       function.provariadic <> 0,
		       function.pronargdefaults::int4,
		       function.prorettype = 'pg_catalog.void'::regtype::oid,
		       function.prorettype = 'pg_catalog.record'::regtype::oid,
		       coalesce((
		           SELECT relation.relname::text
		           FROM pg_catalog.pg_class AS relation
		           WHERE relation.oid = returned.typrelid
		             AND relation.relnamespace = function.pronamespace
		             AND relation.relkind IN ('r', 'p', 'v', 'm', 'f')
		       ), ''),
		       returned.typtype = 'c',`+typeColumns+`
		FROM pg_catalog.pg_proc AS function
		JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = function.pronamespace
		JOIN pg_catalog.pg_type AS returned ON returned.oid = function.prorettype`+resolvedTypes("returned.oid")+callableFunctions+`
		ORDER BY function.proname, function.oid`,
		schema,
	)
	if err != nil {
		return nil, fmt.Errorf("describe functions: %w", err)
	}
	var headers []functionHeader
	for rows.Next() {
		var (
			header      functionHeader
			returnsVoid bool
			relation    string
			composite   bool
			scalar      Column
		)
		err := rows.Scan(&header.oid, &header.function.Name, &header.function.ReturnsSet, &header.variadic, &header.defaultsCount,
			&returnsVoid, &header.returnsRecord, &relation, &composite, &scalar.TypeName, &scalar.IsArray, &scalar.EnumValues)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("describe functions: %w", err)
		}
		switch {
		case returnsVoid:
			header.function.Result = Result{Kind: ReturnVoid}
		case relation != "":
			header.function.Result = Result{Kind: ReturnRow, Relation: relation}
		case header.returnsRecord, composite:
			// Records get their fields from OUT parameters in complete; other composite
			// types are not described.
			header.function.Result = Result{Kind: ReturnUnknown}
		default:
			// A function may return null whatever its declared type.
			scalar.Nullable = true
			header.function.Result = Result{Kind: ReturnScalar, Scalar: scalar}
		}
		headers = append(headers, header)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("describe functions: %w", err)
	}
	return headers, nil
}

// readParameters lists every parameter, input and output, of the functions of schema, by
// function oid and in declaration order.
func readParameters(ctx context.Context, pool *pgxpool.Pool, schema string) (map[int64][]parameter, error) {
	rows, err := pool.Query(ctx, `
		SELECT function.oid::int8,
		       coalesce(function.proargnames[parameter.position], '')::text,
		       coalesce(function.proargmodes[parameter.position]::text, 'i'),`+typeColumns+`
		FROM pg_catalog.pg_proc AS function
		JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = function.pronamespace
		CROSS JOIN LATERAL unnest(coalesce(function.proallargtypes, function.proargtypes::oid[])) WITH ORDINALITY AS parameter(type_oid, position)
		JOIN pg_catalog.pg_type AS declared ON declared.oid = parameter.type_oid`+resolvedTypes("declared.oid")+callableFunctions+`
		ORDER BY function.oid, parameter.position`,
		schema,
	)
	if err != nil {
		return nil, fmt.Errorf("describe function parameters: %w", err)
	}
	parameters := map[int64][]parameter{}
	for rows.Next() {
		var (
			oid   int64
			found parameter
		)
		err := rows.Scan(&oid, &found.name, &found.mode, &found.TypeName, &found.IsArray, &found.EnumValues)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("describe function parameters: %w", err)
		}
		parameters[oid] = append(parameters[oid], found)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("describe function parameters: %w", err)
	}
	return parameters, nil
}

// complete adds the arguments, and the fields of a record result, to a function header. It
// reports false for a version the rest API cannot call.
func complete(header functionHeader, parameters []parameter) (Function, bool) {
	if header.variadic {
		return Function{}, false
	}
	function := header.function
	var fields []Column
	for _, found := range parameters {
		// i: in, b: inout, o: out, t: a column of RETURNS TABLE, v: variadic.
		if found.mode == "i" || found.mode == "b" {
			if found.name == "" {
				return Function{}, false
			}
			function.Arguments = append(function.Arguments, Argument{Column: Column{
				Name: found.name, TypeName: found.TypeName, IsArray: found.IsArray, EnumValues: found.EnumValues,
			}})
		}
		if found.mode == "o" || found.mode == "b" || found.mode == "t" {
			fields = append(fields, Column{
				Name: found.name, TypeName: found.TypeName, IsArray: found.IsArray, EnumValues: found.EnumValues, Nullable: true,
			})
		}
	}
	// Defaults belong to the last inputs.
	for index := len(function.Arguments) - header.defaultsCount; index < len(function.Arguments); index++ {
		if index >= 0 {
			function.Arguments[index].Optional = true
		}
	}
	if header.returnsRecord && len(fields) > 0 && !slices.ContainsFunc(fields, func(field Column) bool { return field.Name == "" }) {
		function.Result = Result{Kind: ReturnRecord, Fields: fields}
	}
	return function, true
}

func functionConstant(name string) string {
	return strings.TrimSuffix(schemaName(name), "Row") + "Function"
}

func resultSchema(result Result) string {
	switch result.Kind {
	case ReturnVoid:
		return "z.null()"
	case ReturnScalar:
		return zodType(result.Scalar)
	case ReturnRow:
		return schemaName(result.Relation)
	case ReturnRecord:
		return objectSchema(result.Fields, "  ")
	case ReturnUnknown:
		return "z.unknown()"
	}
	panic(fmt.Sprintf("unknown return kind %d", result.Kind))
}

func versionResult(function Function) string {
	schema := resultSchema(function.Result)
	if function.ReturnsSet {
		return "z.array(" + schema + ")"
	}
	return schema
}

func argumentsSchema(arguments []Argument) string {
	if len(arguments) == 0 {
		return "z.object({})"
	}
	var builder strings.Builder
	builder.WriteString("z.object({\n")
	for _, argument := range arguments {
		schema := zodType(argument.Column)
		if argument.Optional {
			schema += ".optional()"
		}
		fmt.Fprintf(&builder, "    %s: %s,\n", propertyName(argument.Name), schema)
	}
	builder.WriteString("  })")
	return builder.String()
}

// objectSchema writes a z.object of columns, indented to sit inside a definition.
func objectSchema(columns []Column, indent string) string {
	var builder strings.Builder
	builder.WriteString("z.object({\n")
	for _, column := range columns {
		fmt.Fprintf(&builder, "%s  %s: %s,\n", indent, propertyName(column.Name), zodType(column))
	}
	builder.WriteString(indent + "})")
	return builder.String()
}

// union writes one schema, or a z.union of the distinct ones, in order.
func union(schemas []string) string {
	var distinct []string
	for _, schema := range schemas {
		if !slices.Contains(distinct, schema) {
			distinct = append(distinct, schema)
		}
	}
	if len(distinct) == 1 {
		return distinct[0]
	}
	return "z.union([" + strings.Join(distinct, ", ") + "])"
}

// renderFunction writes the definition of a function for baseveo.rpc. The versions of an
// overloaded function share one definition: their arguments and results become unions, as the
// rest API picks the version from the names of the arguments.
func renderFunction(builder *strings.Builder, versions []Function) {
	name := versions[0].Name
	constant := functionConstant(name)
	arguments := make([]string, len(versions))
	results := make([]string, len(versions))
	for index, version := range versions {
		arguments[index] = argumentsSchema(version.Arguments)
		results[index] = versionResult(version)
	}
	fmt.Fprintf(builder, "\n/** The function %s, to call with `baseveo.rpc(%s, arguments)`. */\n", quote(name), constant)
	fmt.Fprintf(builder, "export const %s = {\n", constant)
	fmt.Fprintf(builder, "  name: %s,\n", quote(name))
	fmt.Fprintf(builder, "  arguments: %s,\n", union(arguments))
	fmt.Fprintf(builder, "  returns: %s,\n", union(results))
	builder.WriteString("};\n")
	prefix := typeName(name)
	fmt.Fprintf(builder, "export type %sArguments = z.input<typeof %s.arguments>;\n", prefix, constant)
	fmt.Fprintf(builder, "export type %sResult = z.output<typeof %s.returns>;\n", prefix, constant)
}
