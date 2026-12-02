package recoverylock

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"cosmossdk.io/core/address"
	"cosmossdk.io/log"
	"github.com/regen-network/regen-ledger/v7/app/recoverylock/core"
)

const (
	AccountPrefix    = "regen"
	mainnet          = "regen-1"
	unbondingSeconds = 1814400
	expiryMargin     = 7 * 86400
	placeholder      = "SET_BEFORE_TAG"
	recoveryAddress  = "regen1ng0kmvd2rz7mzh9x6227n8mqc43whn58h37pek"
)

var feePayers = []string{
	"regen1mhwea2pnk7td6pt44fwl2r8vx4nhm2dc7nvydl",
	"regen1m0rl5rjq8djmzm9heqzhwlxd8l7aj4v3nzaym9",
}

type manifest struct {
	Recovery   string   `json:"recovery_address"`
	Payers     []string `json:"fee_payers"`
	Unbonding  int64    `json:"unbonding_seconds"`
	ListSHA256 string   `json:"list_sha256"`
	ListCount  int      `json:"list_count"`
	TestValues bool     `json:"test_values"`
	Activation setting  `json:"activation_height"`
	Estimate   setting  `json:"activation_time_estimate"`
	RefHeight  setting  `json:"estimate_ref_height"`
	RefTime    setting  `json:"estimate_ref_time"`
	Expiry     setting  `json:"expiry_time"`
}

var manifestKeys = []string{
	"activation_height", "activation_time_estimate", "estimate_ref_height",
	"estimate_ref_time", "expiry_time", "fee_payers", "list_count", "list_sha256",
	"recovery_address", "test_values", "unbonding_seconds",
}

type setting struct {
	value   int64
	pending bool
}

func (s *setting) UnmarshalJSON(raw []byte) error {
	if string(raw) == strconv.Quote(placeholder) {
		s.pending = true
		return nil
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || n <= 0 {
		return fmt.Errorf("invalid recovery lock setting %q", raw)
	}
	s.value = n
	return nil
}

// Config selects a manifest using the application chain ID.
func Config(chainID string, ac address.Codec, blocked map[string]bool, logger log.Logger) (*core.Config, error) {
	if chainID == "" {
		return nil, nil
	}
	if chainID != mainnet {
		return testConfig(chainID, ac, blocked, logger)
	}
	return loadManifest(listedFile, paramsFile, ac, blocked, false, logger)
}

func loadManifest(list []byte, params []byte, ac address.Codec, blocked map[string]bool, test bool, logger log.Logger) (*core.Config, error) {
	parsed, err := strictJSON(params)
	if err != nil {
		return nil, fmt.Errorf("recovery lock manifest: %w", err)
	}
	obj, ok := parsed.(map[string]any)
	if !ok || !slices.Equal(slices.Sorted(maps.Keys(obj)), manifestKeys) {
		return nil, fmt.Errorf("recovery lock manifest keys are invalid")
	}
	var m manifest
	if err := json.Unmarshal(params, &m); err != nil {
		return nil, fmt.Errorf("recovery lock manifest: %w", err)
	}
	if m.TestValues != test || (!test && (m.Recovery != recoveryAddress || !slices.Equal(m.Payers, feePayers))) {
		return nil, fmt.Errorf("recovery lock manifest addresses or mode do not match the chain")
	}
	digest := sha256.Sum256(list)
	if hex.EncodeToString(digest[:]) != m.ListSHA256 || !bytes.HasSuffix(list, []byte("\n")) {
		return nil, fmt.Errorf("recovery lock list checksum or format is invalid")
	}
	lines := strings.Split(string(list[:len(list)-1]), "\n")
	if len(lines) != m.ListCount || !slices.IsSorted(lines) || len(slices.Compact(slices.Clone(lines))) != len(lines) {
		return nil, fmt.Errorf("recovery lock list must be sorted, unique and match list_count")
	}
	if m.Activation.pending || m.Estimate.pending || m.RefHeight.pending || m.RefTime.pending || m.Expiry.pending {
		if test {
			return nil, nil
		}
		return nil, fmt.Errorf("recovery lock manifest has %s values", placeholder)
	}
	if m.Activation.value <= m.RefHeight.value || m.RefHeight.value == 0 ||
		m.Estimate.value <= m.RefTime.value || m.RefTime.value == 0 ||
		m.Expiry.value <= m.Estimate.value || m.Unbonding <= 0 {
		return nil, fmt.Errorf("recovery lock heights and times are invalid")
	}
	if !test && (m.Unbonding != unbondingSeconds || m.Expiry.value-m.Estimate.value < 2*unbondingSeconds+expiryMargin) {
		return nil, fmt.Errorf("recovery lock expiry must cover two unbonding periods and seven days")
	}
	convert := func(a string) ([]byte, error) {
		b, err := ac.StringToBytes(a)
		if err != nil {
			return nil, err
		}
		canonical, err := ac.BytesToString(b)
		if err != nil || a != canonical || blocked[a] || (!test && slices.Contains(knownTestAccounts, a)) {
			return nil, fmt.Errorf("recovery lock manifest address %q is invalid", a)
		}
		return b, nil
	}
	rec, err := convert(m.Recovery)
	if err != nil {
		return nil, err
	}
	listed := make([][]byte, 0, len(lines))
	for _, a := range lines {
		b, err := convert(a)
		if err != nil {
			return nil, err
		}
		listed = append(listed, b)
	}
	payers := make([][]byte, 0, len(m.Payers))
	for _, a := range m.Payers {
		b, err := convert(a)
		if err != nil {
			return nil, err
		}
		payers = append(payers, b)
	}
	cfg, err := core.NewConfig(listed, rec, payers, m.Activation.value, m.Expiry.value)
	if err != nil {
		return nil, err
	}
	if logger != nil {
		mode := "production"
		if test {
			mode = "test"
		}
		logger.Info("recovery lock config",
			"mode", mode,
			"activation_height", m.Activation.value,
			"expiry_time", m.Expiry.value,
			"expiry_utc", time.Unix(m.Expiry.value, 0).UTC().Format(time.RFC3339),
			"recovery_address", m.Recovery,
			"fee_payers", len(payers),
			"list_count", m.ListCount,
			"list_sha256", m.ListSHA256,
			"params_sha256", fmt.Sprintf("%x", sha256.Sum256(params)),
		)
	}
	return cfg, nil
}
