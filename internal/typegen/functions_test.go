package typegen_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/typegen"
)

func TestRenderWritesADefinitionPerFunction(t *testing.T) {
	relations := []typegen.Relation{{Name: "todos", Columns: []typegen.Column{{Name: "id", TypeName: "int8"}}}}
	functions := []typegen.Function{{
		Name: "add_todo",
		Arguments: []typegen.Argument{
			{Column: typegen.Column{Name: "title", TypeName: "text"}},
			{Column: typegen.Column{Name: "due", TypeName: "date"}, Optional: true},
		},
		Result: typegen.Result{Kind: typegen.ReturnRow, Relation: "todos"},
	}}

	rendered, err := typegen.Render("public", relations, functions)

	require.NoError(t, err)
	assert.Contains(t, rendered, `
/** The function "add_todo", to call with `+"`baseveo.rpc(addTodoFunction, arguments)`"+`. */
export const addTodoFunction = {
  name: "add_todo",
  arguments: z.object({
    title: z.string(),
    due: z.string().optional(),
  }),
  returns: todosRow,
};
export type AddTodoArguments = z.input<typeof addTodoFunction.arguments>;
export type AddTodoResult = z.output<typeof addTodoFunction.returns>;
`)
}

func TestRenderDescribesEachKindOfFunctionResult(t *testing.T) {
	tests := []struct {
		name     string
		function typegen.Function
		want     string
	}{
		{
			name:     "void",
			function: typegen.Function{Name: "nothing", Result: typegen.Result{Kind: typegen.ReturnVoid}},
			want:     "  arguments: z.object({}),\n  returns: z.null(),\n",
		},
		{
			name: "nullable scalar",
			function: typegen.Function{Name: "count_todos", Result: typegen.Result{
				Kind: typegen.ReturnScalar, Scalar: typegen.Column{TypeName: "int4", Nullable: true},
			}},
			want: "  returns: z.number().nullable(),\n",
		},
		{
			name: "set of rows",
			function: typegen.Function{Name: "my_todos", ReturnsSet: true, Result: typegen.Result{
				Kind: typegen.ReturnRow, Relation: "todos",
			}},
			want: "  returns: z.array(todosRow),\n",
		},
		{
			name: "out parameters",
			function: typegen.Function{Name: "split", Result: typegen.Result{Kind: typegen.ReturnRecord, Fields: []typegen.Column{
				{Name: "head", TypeName: "text", Nullable: true},
				{Name: "tail", TypeName: "text", Nullable: true},
			}}},
			want: "  returns: z.object({\n    head: z.string().nullable(),\n    tail: z.string().nullable(),\n  }),\n",
		},
		{
			name:     "bare record",
			function: typegen.Function{Name: "anything", ReturnsSet: true, Result: typegen.Result{Kind: typegen.ReturnUnknown}},
			want:     "  returns: z.array(z.unknown()),\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rendered, err := typegen.Render("public", nil, []typegen.Function{test.function})

			require.NoError(t, err)
			assert.Contains(t, rendered, test.want)
		})
	}
}

func TestRenderJoinsTheVersionsOfAnOverloadedFunction(t *testing.T) {
	number := typegen.Result{Kind: typegen.ReturnScalar, Scalar: typegen.Column{TypeName: "int4", Nullable: true}}
	functions := []typegen.Function{
		{Name: "double", Arguments: []typegen.Argument{{Column: typegen.Column{Name: "value", TypeName: "int4"}}}, Result: number},
		{Name: "double", Arguments: []typegen.Argument{{Column: typegen.Column{Name: "text", TypeName: "text"}}}, Result: number},
	}

	rendered, err := typegen.Render("public", nil, functions)

	require.NoError(t, err)
	assert.Contains(t, rendered, "  arguments: z.union([z.object({\n    value: z.number(),\n  }), z.object({\n    text: z.string(),\n  })]),\n")
	assert.Contains(t, rendered, "  returns: z.number().nullable(),\n")
	assert.Equal(t, 1, strings.Count(rendered, "export const doubleFunction"))
}

func TestRenderRefusesTwoFunctionsWithTheSameName(t *testing.T) {
	_, err := typegen.Render("public", nil, []typegen.Function{{Name: "add_todo"}, {Name: "addTodo"}})

	require.ErrorIs(t, err, typegen.ErrNameClash)
}
