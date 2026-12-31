/*
Copyright IBM Corp. All Rights Reserved.

SPDX-License-Identifier: Apache-2.0
*/

package db

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Chaguar/common/api/committerpb"

	"github.com/Chaguar/block-explorer/pkg/types"
	"github.com/Chaguar/block-explorer/pkg/util"
)

const backfillMigration = "migrations/002_backfill_meta_namespace_policies.sql"

func TestBackfillMetaNamespacePolicies(t *testing.T) {
	t.Parallel()
	env := NewDatabaseTestEnv(t)
	ctx := t.Context()

	// Longer than 57 bytes so Postgres' base64 encoder would insert line breaks.
	longValue := make([]byte, 200)
	for i := range longValue {
		longValue[i] = byte(i)
	}

	metaTx := func(txNum uint64, txID string, code committerpb.Status, rw types.ReadWriteRecord) types.TxRecord {
		return types.TxRecord{
			TxNum: txNum, TxID: txID, ValidationCode: code,
			Namespaces: []types.TxNamespaceRecord{
				{NsID: committerpb.MetaNamespaceID, ReadWrites: []types.ReadWriteRecord{rw}},
			},
		}
	}
	txID := func(n string) string { return "000000000000000000000000000000000000000000000000000000000000000" + n }

	// Blocks are written without Policies, as older explorer versions did.
	require.NoError(t, NewBlockWriter(env.Pool).WriteProcessedBlock(ctx, &types.ProcessedBlock{
		BlockInfo: &types.BlockInfo{Number: 1, PreviousHash: []byte("p"), DataHash: []byte("d")},
		Data: &types.ParsedBlockData{Transactions: []types.TxRecord{
			metaTx(0, txID("1"), committerpb.Status_COMMITTED,
				types.ReadWriteRecord{Key: []byte("basic"), Value: longValue}),
			metaTx(1, txID("2"), committerpb.Status_COMMITTED,
				types.ReadWriteRecord{Key: []byte("basic"), ReadVersion: util.Ptr(uint64(0)), Value: []byte("v1")}),
			metaTx(2, txID("3"), committerpb.Status_ABORTED_MVCC_CONFLICT,
				types.ReadWriteRecord{Key: []byte("aborted"), Value: []byte("x")}),
			metaTx(3, txID("4"), committerpb.Status_COMMITTED,
				types.ReadWriteRecord{Key: []byte("deleted"), ReadVersion: util.Ptr(uint64(0)), Value: nil}),
		}},
	}))

	sqlBytes, err := migrationsFS.ReadFile(backfillMigration)
	require.NoError(t, err)

	// Running it twice must be harmless (ON CONFLICT DO NOTHING).
	for range 2 {
		_, err = env.Pool.Exec(ctx, string(sqlBytes))
		require.NoError(t, err)
	}

	all, err := env.Queries.GetNamespacePolicies(ctx, "basic")
	require.NoError(t, err)
	require.Len(t, all, 2)

	// ORDER BY version DESC: update first, then creation.
	assert.Equal(t, int64(1), all[0].Version)
	assert.JSONEq(t, `{"policy_bytes":"`+base64.StdEncoding.EncodeToString([]byte("v1"))+`"}`, string(all[0].Policy))
	assert.Equal(t, int64(0), all[1].Version)
	var created struct {
		PolicyBytes string `json:"policy_bytes"`
	}
	require.NoError(t, json.Unmarshal(all[1].Policy, &created))
	assert.Equal(t, base64.StdEncoding.EncodeToString(longValue), created.PolicyBytes)

	for _, ns := range []string{"aborted", "deleted"} {
		rows, err := env.Queries.GetNamespacePolicies(ctx, ns)
		require.NoError(t, err)
		assert.Empty(t, rows, ns)
	}
}
