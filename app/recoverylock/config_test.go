package recoverylock

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"cosmossdk.io/log"
	authcodec "github.com/cosmos/cosmos-sdk/codec/address"
	"github.com/stretchr/testify/require"
)

func TestManifestFixtures(t *testing.T) {
	ac := authcodec.NewBech32Codec(AccountPrefix)
	cfg, err := Config("", ac, nil, nil)
	require.NoError(t, err)
	require.Nil(t, cfg)

	for i, expected := range []string{
		"dddd9ea833b796dd0575aa5df50cec35677da9b8",
		"dbc7fa0e403b65b16cb7c805777ccd3ffdd95591",
	} {
		addr, err := ac.StringToBytes(feePayers[i])
		require.NoError(t, err)
		require.Len(t, addr, 20)
		require.Equal(t, expected, hex.EncodeToString(addr))
	}

	list, err := os.ReadFile("testdata/listed.txt")
	require.NoError(t, err)
	fixture, err := os.ReadFile("testdata/params.json")
	require.NoError(t, err)
	_, err = loadManifest(list, fixture, ac, nil, false, nil)
	require.ErrorContains(t, err, "addresses or mode")
	pending := bytes.Replace(fixture, []byte(`"activation_height": 2`), []byte(`"activation_height": "SET_BEFORE_TAG"`), 1)
	cfg, err = loadManifest(list, pending, ac, nil, true, nil)
	require.NoError(t, err)
	require.Nil(t, cfg)
	cfg, err = loadManifest(list, fixture, ac, nil, true, nil)
	require.NoError(t, err)
	require.False(t, cfg.Active(1, 102))
	require.True(t, cfg.Active(2, 102))
	require.False(t, cfg.Active(2, 1000))
	_, err = loadManifest(append(bytes.Clone(list), 'x'), fixture, ac, nil, true, nil)
	require.ErrorContains(t, err, "checksum")
}

func TestManifestStartupLog(t *testing.T) {
	list, err := os.ReadFile("testdata/listed.txt")
	require.NoError(t, err)
	params, err := os.ReadFile("testdata/params.json")
	require.NoError(t, err)
	var output bytes.Buffer
	logger := log.NewLogger(&output, log.OutputJSONOption())
	cfg, err := loadManifest(list, params, authcodec.NewBech32Codec(AccountPrefix), nil, true, logger)
	require.NoError(t, err)
	require.NotNil(t, cfg)

	var fields map[string]any
	require.NoError(t, json.Unmarshal(output.Bytes(), &fields))
	require.Equal(t, "recovery lock config", fields["message"])
	require.Equal(t, "test", fields["mode"])
	require.Equal(t, float64(2), fields["activation_height"])
	require.Equal(t, float64(1000), fields["expiry_time"])
	require.Equal(t, "1970-01-01T00:16:40Z", fields["expiry_utc"])
	require.Equal(t, "regen1qaj0mtuv3e35ty29raxu38yd0cdda9nqmuy9mk", fields["recovery_address"])
	require.Equal(t, float64(2), fields["fee_payers"])
	require.Equal(t, float64(3), fields["list_count"])
	require.Equal(t, "92b70295363fffcd1db4b6e29c9ed05c389c0fd21a40969c2e9e33ac7207a4d7", fields["list_sha256"])
	require.Equal(t, "ff83f07dba0ccdce844f2e0e1919460fcf362e314ea8aa16bc7aec3574003a46", fields["params_sha256"])
}

func TestManifestKeys(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "config.go", nil, 0)
	require.NoError(t, err)
	var keys []string
	ast.Inspect(file, func(node ast.Node) bool {
		decl, ok := node.(*ast.TypeSpec)
		if !ok || decl.Name.Name != "manifest" {
			return true
		}
		fields, ok := decl.Type.(*ast.StructType)
		require.True(t, ok)
		for _, field := range fields.Fields.List {
			require.NotNil(t, field.Tag)
			tag, err := strconv.Unquote(field.Tag.Value)
			require.NoError(t, err)
			value, ok := strings.CutPrefix(tag, "json:")
			require.True(t, ok)
			key, err := strconv.Unquote(value)
			require.NoError(t, err)
			keys = append(keys, key)
		}
		return false
	})
	slices.Sort(keys)
	require.Equal(t, keys, manifestKeys)
}
