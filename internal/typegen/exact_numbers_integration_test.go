//go:build integration

package typegen_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/typegen"
)

func TestExactNumbersAreGeneratedAsStringsThroughDomainsArraysViewsAndFunctions(t *testing.T) {
	pool := connect(t)
	_, err := pool.Exec(t.Context(), `
		DROP SCHEMA IF EXISTS typegen_exact CASCADE;
		CREATE SCHEMA typegen_exact;
		CREATE DOMAIN typegen_exact.money_amount AS numeric(14,2);
		CREATE DOMAIN typegen_exact.positive_amount AS typegen_exact.money_amount CHECK (VALUE > 0);
		CREATE DOMAIN typegen_exact.amount_list AS numeric[];
		CREATE DOMAIN typegen_exact.small_count AS smallint;
		CREATE TABLE typegen_exact.payments (
			id bigint PRIMARY KEY,
			amount numeric(14,2) NOT NULL,
			rate numeric,
			price typegen_exact.money_amount,
			charged typegen_exact.positive_amount,
			splits numeric[],
			prices typegen_exact.money_amount[],
			totals typegen_exact.amount_list,
			keys int8[],
			rank smallint,
			counts typegen_exact.small_count[],
			quantity integer,
			ratio real,
			score double precision
		);
		CREATE VIEW typegen_exact.payment_amounts AS SELECT id, amount FROM typegen_exact.payments;
		CREATE FUNCTION typegen_exact.refund(amount numeric) RETURNS TABLE (total numeric)
			LANGUAGE sql AS 'SELECT amount';
		CREATE FUNCTION typegen_exact.summary(amount numeric) RETURNS TABLE (total numeric, count integer)
			LANGUAGE sql AS 'SELECT amount, 1';
		CREATE FUNCTION typegen_exact.fee() RETURNS typegen_exact.money_amount LANGUAGE sql AS 'SELECT 0.30';`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), "DROP SCHEMA typegen_exact CASCADE")
		require.NoError(t, err)
	})
	relations, err := typegen.Read(t.Context(), pool, "typegen_exact")
	require.NoError(t, err)
	functions, err := typegen.ReadFunctions(t.Context(), pool, "typegen_exact")
	require.NoError(t, err)

	rendered, err := typegen.Render("typegen_exact", relations, functions)

	require.NoError(t, err)
	for _, expected := range []string{
		"  id: z.string(),\n",
		"  amount: z.string(),\n",
		"  rate: z.string().nullable(),\n",
		"  price: z.string().nullable(),\n",
		"  charged: z.string().nullable(),\n",
		"  splits: z.array(z.string()).nullable(),\n",
		"  prices: z.array(z.string()).nullable(),\n",
		"  totals: z.array(z.string()).nullable(),\n",
		"  keys: z.array(z.string()).nullable(),\n",
		"  rank: z.number().nullable(),\n",
		"  counts: z.array(z.number()).nullable(),\n",
		"  quantity: z.number().nullable(),\n",
		"  ratio: z.number().nullable(),\n",
		"  score: z.number().nullable(),\n",
		"/** A row of the view \"payment_amounts\". */\nexport const paymentAmountsRow = z.object({\n" + explanation("  ") +
			"  id: z.string().nullable(),\n  amount: z.string().nullable(),\n});\n",
		// A table of one column is a set of its values, as the rest API returns it.
		"  name: \"refund\",\n  arguments: z.object({\n    amount: z.string(),\n  }),\n  returns: z.array(z.string().nullable()),\n",
		"  name: \"summary\",\n  arguments: z.object({\n    amount: z.string(),\n  }),\n" +
			"  returns: z.array(z.object({\n    total: z.string().nullable(),\n    count: z.number().nullable(),\n  })),\n",
		"  returns: z.string().nullable(),\n",
	} {
		assert.Contains(t, rendered, expected)
	}
}
