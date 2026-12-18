package typegen_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/typegen"
)

// explanation is the comment above the first exact number, indented as its field.
func explanation(indent string) string {
	return indent + "// numeric and bigint values arrive as strings holding every digit, as the rest API and\n" +
		indent + "// Realtime send them: a JavaScript number would round amounts, and bigint keys beyond\n" +
		indent + "// 2^53. Compute with a decimal library, or in SQL.\n"
}

func TestExactNumbersBecomeStrings(t *testing.T) {
	tests := []struct {
		name     string
		column   typegen.Column
		expected string
	}{
		{name: "numeric", column: typegen.Column{Name: "amount", TypeName: "numeric"}, expected: "amount: z.string(),"},
		{name: "bigint", column: typegen.Column{Name: "id", TypeName: "int8"}, expected: "id: z.string(),"},
		{name: "numeric array", column: typegen.Column{Name: "splits", TypeName: "numeric", IsArray: true}, expected: "splits: z.array(z.string()),"},
		{name: "nullable numeric", column: typegen.Column{Name: "price", TypeName: "numeric", Nullable: true}, expected: "price: z.string().nullable(),"},
		{name: "smallint stays a number", column: typegen.Column{Name: "rank", TypeName: "int2"}, expected: "rank: z.number(),"},
		{name: "integer stays a number", column: typegen.Column{Name: "quantity", TypeName: "int4"}, expected: "quantity: z.number(),"},
		{name: "real stays a number", column: typegen.Column{Name: "ratio", TypeName: "float4"}, expected: "ratio: z.number(),"},
		{name: "double stays a number", column: typegen.Column{Name: "score", TypeName: "float8"}, expected: "score: z.number(),"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			relations := []typegen.Relation{{Name: "payments", Columns: []typegen.Column{test.column}}}

			rendered, err := typegen.Render("public", relations, nil)

			require.NoError(t, err)
			assert.Contains(t, rendered, "\n  "+test.expected+"\n")
		})
	}
}

func TestTheFirstExactNumberIsExplainedOnce(t *testing.T) {
	relations := []typegen.Relation{
		{Name: "payments", Columns: []typegen.Column{
			{Name: "label", TypeName: "text"}, {Name: "amount", TypeName: "numeric"}, {Name: "id", TypeName: "int8"},
		}},
		{Name: "refunds", Columns: []typegen.Column{{Name: "amount", TypeName: "numeric"}}},
	}

	rendered, err := typegen.Render("public", relations, nil)

	require.NoError(t, err)
	assert.Contains(t, rendered, "  label: z.string(),\n"+explanation("  ")+"  amount: z.string(),\n  id: z.string(),\n")
	assert.Equal(t, 1, strings.Count(rendered, "numeric and bigint values arrive as strings"))
}

func TestNoExplanationWithoutExactNumbers(t *testing.T) {
	relations := []typegen.Relation{{Name: "notes", Columns: []typegen.Column{{Name: "id", TypeName: "int4"}}}}

	rendered, err := typegen.Render("public", relations, nil)

	require.NoError(t, err)
	assert.NotContains(t, rendered, "values arrive as strings")
}

func TestFunctionsTakeAndReturnExactNumbersAsStrings(t *testing.T) {
	functions := []typegen.Function{{
		Name:      "refund",
		Arguments: []typegen.Argument{{Column: typegen.Column{Name: "amount", TypeName: "numeric"}}},
		Result:    typegen.Result{Kind: typegen.ReturnRecord, Fields: []typegen.Column{{Name: "total", TypeName: "numeric", Nullable: true}}},
	}, {
		Name:       "payment_ids",
		ReturnsSet: true,
		Result:     typegen.Result{Kind: typegen.ReturnScalar, Scalar: typegen.Column{TypeName: "int8", Nullable: true}},
	}}

	rendered, err := typegen.Render("public", nil, functions)

	require.NoError(t, err)
	assert.Contains(t, rendered, "  arguments: z.object({\n"+explanation("    ")+"    amount: z.string(),\n  }),\n")
	assert.Contains(t, rendered, "    total: z.string().nullable(),\n")
	assert.Contains(t, rendered, "  returns: z.array(z.string().nullable()),\n")
	assert.Equal(t, 1, strings.Count(rendered, "numeric and bigint values arrive as strings"))
}
