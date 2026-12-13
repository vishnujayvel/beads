//go:build cgo

// Contributed by gascity from bd-enterprise (internal/enterprise/httpstore/served_config_write_test.go@49d1df2f6)
// to OSS beads under the MIT license.

package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/steveyegge/beads/backend/conformance"
	"github.com/steveyegge/beads/internal/httpclient/wire"
	"github.com/steveyegge/beads/internal/types"
	"github.com/steveyegge/beads/issueops"
)

// The claims about the config WRITE half that the shared contract cannot make,
// because each of them is about something only THIS leg has: an operation that
// redacts its own answer, an operation that bounds a value the role does not, a
// PUT whose second call must not be short-circuited, and a server that refuses
// a config.yaml-only key to a caller that never ran this client.
//
// They are here rather than in the unit tier because each needs a real server:
// the redaction predicate, the two edge bounds and the write-through are all the
// SERVER's, and a stub transport would let this file assert whatever it liked
// about them.

// TestServedConfigWriteAnswersTheReadThatFollowsIt is the redaction doctrine,
// pinned on both sides of the one key it changes anything for.
//
// The operation PERMITS a credential-bearing write and WITHHOLDS the value from
// its own answer — one projection serves the write and the read, so the body of
// a PUT is byte-identical to the body of the GET after it. That leaves a
// successful write whose `value` member is absent, and the role's result has no
// spelling for "withheld": reporting "" would tell a caller the plane holds
// nothing under that key, which is the write-side version of the confusion
// RedactedSettingError exists to prevent on the read side.
//
// So the client answers with the value it SENT, and this asserts why that is
// honest rather than convenient: the value really is stored, read RAW from the
// reference store past the wire that hid it.
//
// WHAT THIS CASE CANNOT SAY is that the ordinary key beside it is TRANSCRIBED
// off the answer rather than echoed from the request. Against a correct server
// the two are byte-identical — the operation promises the stored value equals
// the value sent for every key it accepts — so the difference is pinned where it
// is observable, against a transport that answers something else:
// TestSetSettingTranscribesTheAnswerRatherThanEchoingTheRequest. The ordinary
// key runs here anyway, because a client that transcribed the WRONG member would
// fail it.
func TestServedConfigWriteAnswersTheReadThatFollowsIt(t *testing.T) {
	e := newServedEnv(t, "hcfgw1")
	ctx := t.Context()
	settings := servedSettings(t, e)

	// A credential-named key OUTSIDE the config.yaml-only set. The tracker
	// secrets (notion.token, github.token, ...) are yaml-only and never become
	// rows (#7559); that half is the arm at the end.
	const secretKey = "custom.hcfgw1-token"
	const secret = "shhh-real-secret"
	res, err := settings.SetSetting(ctx, issueops.SetSettingRequest{Key: secretKey, Value: secret})
	if err != nil {
		t.Fatalf("SetSetting on a credential-bearing key = %v; the write is permitted and only the ANSWER withholds", err)
	}
	if res.Key != secretKey {
		t.Errorf("SetSetting echoed key %q, want %q", res.Key, secretKey)
	}
	if res.Value != secret {
		t.Errorf("SetSetting reported value %q, want %q: the answer withheld it, and \"\" would say the plane stores nothing there",
			res.Value, secret)
	}

	// Read RAW, past the role and past the wire: the point is that the value the
	// response would not repeat IS the value the workspace now holds.
	stored, err := e.reference.GetConfig(ctx, secretKey)
	if err != nil {
		t.Fatalf("read the stored credential back from the reference store: %v", err)
	}
	if stored != secret {
		t.Errorf("the workspace stores %q under %q, want %q", stored, secretKey, secret)
	}

	// And the READ that follows still withholds, which is the other half of "the
	// PUT body is the GET body": a write does not unlock the key it just wrote.
	if _, err := settings.GetSetting(ctx, issueops.GetSettingRequest{Key: secretKey}); !errors.Is(err, ErrSettingRedacted) {
		t.Errorf("GetSetting after the write = %v, want ErrSettingRedacted; the write does not unlock the read", err)
	}

	// The ordinary key is TRANSCRIBED, not echoed. The server answers this one
	// with the stored value on the wire, so a client that reported the request
	// unconditionally would be indistinguishable here — until a server stored
	// something else.
	const plainKey = "custom.hcfgw1-plain"
	const plain = "  spaces and , commas  "
	res, err = settings.SetSetting(ctx, issueops.SetSettingRequest{Key: plainKey, Value: plain})
	if err != nil {
		t.Fatalf("SetSetting on an ordinary key: %v", err)
	}
	if res.Value != plain {
		t.Errorf("SetSetting reported %q, want the verbatim %q", res.Value, plain)
	}
	got, err := settings.GetSetting(ctx, issueops.GetSettingRequest{Key: plainKey})
	if err != nil || got.Value != plain {
		t.Errorf("GetSetting after the write = (%q, %v), want (%q, nil)", got.Value, err, plain)
	}

	// A config.yaml-only key is REFUSED, not withheld (#7559): this table is
	// replicated by bd dolt push, so a tracker secret must never become a row.
	// This arm pins the CLIENT-side guard (roles_aux.go), which refuses before
	// the dial; the server's own refusal of the same request is
	// TestServedConfigRawPutRefusesYamlOnlyKeys. Read RAW afterwards, past the
	// wire, so a refusal that still wrote fails.
	const yamlOnlyKey = "notion.token"
	if _, err := settings.SetSetting(ctx, issueops.SetSettingRequest{Key: yamlOnlyKey, Value: secret}); !errors.Is(err, issueops.ErrValidation) {
		t.Errorf("SetSetting(%s) = %v, want ErrValidation: a config.yaml-only key is never stored here", yamlOnlyKey, err)
	}
	if stored, err := e.reference.GetConfig(ctx, yamlOnlyKey); err != nil || stored != "" {
		t.Errorf("after the refused write the workspace holds (%q, %v) under %s, want no row", stored, err, yamlOnlyKey)
	}

	// A row an OLDER bd or server stored stays removable through this door:
	// the refusal is on the write only, and removing the row is the repair.
	if err := e.setConfig(ctx, yamlOnlyKey, "legacy-leaked-secret"); err != nil {
		t.Fatalf("seed a legacy %s row on the reference store: %v", yamlOnlyKey, err)
	}
	if _, err := settings.UnsetSetting(ctx, issueops.UnsetSettingRequest{Key: yamlOnlyKey}); err != nil {
		t.Errorf("UnsetSetting(%s) = %v, want the legacy row removed", yamlOnlyKey, err)
	}
	if stored, err := e.reference.GetConfig(ctx, yamlOnlyKey); err != nil || stored != "" {
		t.Errorf("after UnsetSetting the workspace still holds (%q, %v) under %s, want no row", stored, err, yamlOnlyKey)
	}
}

// TestServedConfigRawPutRefusesYamlOnlyKeys is the #7559 proof of concept as
// it was reported: a raw HTTP PUT that never passes through this package's
// client, sent to a real served role. The client refuses these keys before the
// dial, so the arm above cannot see whether the SERVER would store them for a
// caller that skips the client (curl, an older bd, another language).
//
// Each key is checked three ways: a 400, a body that does not repeat the value,
// and the reference store read RAW afterwards. The prefix-only key is matched
// by IsYamlOnlyKey's prefix list and not its exact list, and the seeded legacy
// row shows a refused write leaves an existing row as it was.
func TestServedConfigRawPutRefusesYamlOnlyKeys(t *testing.T) {
	e := newServedEnv(t, "hcfgw4")
	ctx := t.Context()

	const legacy = "legacy-routing-row"
	if err := e.setConfig(ctx, "routing.default", legacy); err != nil {
		t.Fatalf("seed a legacy routing.default row on the reference store: %v", err)
	}

	for _, tc := range []struct {
		key, value, want string
	}{
		{key: "github.token", value: "ghp-SENTINEL-8403", want: ""},
		{key: "routing.default", value: "SENTINEL-8403-routing", want: legacy},  // legacy row must survive
		{key: "federation.hcfgw4-url", value: "SENTINEL-8403-prefix", want: ""}, // prefix list only
	} {
		t.Run(tc.key, func(t *testing.T) {
			status, body := servedRawPutSetting(t, e, tc.key, tc.value)
			if status != http.StatusBadRequest {
				t.Errorf("raw PUT %s = HTTP %d, want 400: %s", tc.key, status, body)
			}
			// Tie the 400 to the #7559 rule rather than to any earlier refusal.
			var problem struct {
				Code   string `json:"code"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal([]byte(body), &problem); err != nil {
				t.Errorf("decode the raw PUT %s answer: %v: %s", tc.key, err, body)
			}
			if problem.Code != "invalid_argument" {
				t.Errorf("raw PUT %s answered code %q, want invalid_argument: %s", tc.key, problem.Code, body)
			}
			for _, want := range []string{tc.key, "config.yaml"} {
				if !strings.Contains(problem.Detail, want) {
					t.Errorf("raw PUT %s detail %q does not name %q", tc.key, problem.Detail, want)
				}
			}
			if strings.Contains(body, tc.value) {
				t.Errorf("raw PUT %s answered with the submitted value: %s", tc.key, body)
			}
			stored, err := e.reference.GetConfig(ctx, tc.key)
			if err != nil {
				t.Fatalf("read %s back from the reference store: %v", tc.key, err)
			}
			if stored != tc.want {
				t.Errorf("after the raw PUT the workspace holds %q under %s, want %q", stored, tc.key, tc.want)
			}
		})
	}
}

// servedRawPutTimeout bounds one raw PUT, so a wedged server fails the case
// instead of hanging it.
const servedRawPutTimeout = wire.DefaultTimeout

// servedRawPutSetting sends PUT /v0/beads/config/{key} with a plain
// http.Client, so nothing in this package's client can refuse it first. The
// v0 path is right under either tier protocol: under BDP the server answers
// both (servedServerConfig).
func servedRawPutSetting(t *testing.T, e *servedEnv, key, value string) (int, string) {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"value": value})
	if err != nil {
		t.Fatalf("encode the PUT body: %v", err)
	}
	target := *e.base
	target.Path = strings.TrimSuffix(target.Path, "/") + "/v0/beads/config/" + url.PathEscape(key)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, target.String(), bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("build PUT %s: %v", target.String(), err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: servedRawPutTimeout}).Do(req)
	if err != nil {
		t.Fatalf("PUT %s: %v", target.String(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read PUT %s: %v", target.String(), err)
	}
	return resp.StatusCode, string(body)
}

// TestServedConfigSetTwiceReachesTheRoleBothTimes pins that this client adds no
// idempotence of its own.
//
// The role's contract is explicit that a write of the value already there still
// performs the write and its projection — a no-op detection would make repairing
// a normalized table that had drifted from its row depend on the row having
// changed — and the wire carries no `changed` member to tempt one. A client that
// compared first would be the only leg on which that repair silently stopped
// happening, and nothing else in this tree would notice.
//
// It is measured through the PROJECTION rather than through the row, because the
// row is what a short-circuit would leave looking correct: the table is
// desynchronized out of band, the same value is written again, and the table has
// to come back.
func TestServedConfigSetTwiceReachesTheRoleBothTimes(t *testing.T) {
	e := newServedEnv(t, "hcfgw2")
	ctx := t.Context()
	settings := servedSettings(t, e)

	const value = "research,ops"
	first, err := settings.SetSetting(ctx, issueops.SetSettingRequest{Key: issueops.SettingKeyTypesCustom, Value: value})
	if err != nil {
		t.Fatalf("the first SetSetting: %v", err)
	}
	if got := servedCustomTypeRows(t, ctx, e); got != 2 {
		t.Fatalf("custom_types holds %d rows after the first write, want 2", got)
	}

	// Desynchronize the projection PAST the role, which is the state the role's
	// contract says a repeated write exists to repair.
	if err := e.exec(ctx, []conformance.SQLStatement{{Query: "DELETE FROM custom_types"}}); err != nil {
		t.Fatalf("desynchronize the projection: %v", err)
	}
	if got := servedCustomTypeRows(t, ctx, e); got != 0 {
		t.Fatalf("custom_types holds %d rows after the delete, want 0; the case proves nothing", got)
	}

	second, err := settings.SetSetting(ctx, issueops.SetSettingRequest{Key: issueops.SettingKeyTypesCustom, Value: value})
	if err != nil {
		t.Fatalf("the second SetSetting: %v", err)
	}
	if got := servedCustomTypeRows(t, ctx, e); got != 2 {
		t.Errorf("custom_types holds %d rows after re-writing the same value, want 2: the second write did not reach the role, "+
			"so a table that had drifted from its row can never be repaired through this client", got)
	}
	// And the two answers are the same answer. There is no `already_set` on this
	// surface and this client must not invent one.
	if first != second {
		t.Errorf("the two writes answered %+v and %+v; a PUT's second answer is its first", first, second)
	}
}

// TestServedConfigWriteBoundsAreTheRolesOnBothLegs is measured against the
// reference store through its OWN role so "the two legs agree" is observed
// rather than asserted.
//
// Both bounds are the ROLE's: workapi.ValidateSettingWrite applies them on every
// leg, so the same request is ErrValidation over http and ErrValidation from the
// reference store's own WorkspaceConfig. Before the bound moved onto the role,
// the reference store's role let the write reach the column, which refused it
// with a driver error no caller could classify, and the HTTP operation's edge
// check was the only typed refusal there was (L-config-bounds, now retired).
//
// THE HTTP LEG'S REFUSAL IS THIS CLIENT'S, raised before the dial
// (TestConfigWritesRefuseBeforeTheDial), because the client restates the role's
// rules. So the operation's own edge check is not what answers here; it is
// pinned in internal/httpapi (settings_write_test.go), where it still answers
// an older client that sends the request.
//
// THE CEILING ITSELF IS ASSERTED FIRST, on both legs. Without it the case would
// pass against a role that refused every value: what makes the refusal a BOUND
// rather than a blanket is that exactly types.MaxTextBytes bytes is stored.
func TestServedConfigWriteBoundsAreTheRolesOnBothLegs(t *testing.T) {
	e := newServedEnv(t, "hcfgw3")
	ctx := t.Context()
	settings := servedSettings(t, e)
	reference, err := e.reference.WorkspaceConfig()
	if err != nil {
		t.Fatalf("the reference store's WorkspaceConfig(): %v", err)
	}
	legs := []struct {
		name     string
		settings issueops.WorkspaceConfig
	}{
		{"http", settings},
		{"the reference store's own role", reference},
	}

	atCeiling := strings.Repeat("y", types.MaxTextBytes)
	past := strings.Repeat("y", types.MaxTextBytes+1)
	keyAtCeiling := "custom.hcfgw3-" + strings.Repeat("k", types.MaxFieldLen-len("custom.hcfgw3-"))
	longKey := keyAtCeiling + "k"
	for i, leg := range legs {
		at := fmt.Sprintf("custom.hcfgw3-at-%d", i)
		if _, err := leg.settings.SetSetting(ctx, issueops.SetSettingRequest{Key: at, Value: atCeiling}); err != nil {
			t.Errorf("%s: a value of exactly %d bytes was refused: %v", leg.name, types.MaxTextBytes, err)
		}
		if err := setSettingErr(ctx, leg.settings, fmt.Sprintf("custom.hcfgw3-past-%d", i), past); !errors.Is(err, issueops.ErrValidation) {
			t.Errorf("%s: a value one byte past the column = %v, want ErrValidation", leg.name, err)
		}
		if _, err := leg.settings.SetSetting(ctx, issueops.SetSettingRequest{Key: keyAtCeiling, Value: "v"}); err != nil {
			t.Errorf("%s: a key of exactly %d characters was refused: %v", leg.name, types.MaxFieldLen, err)
		}
		// The KEY bound is on the WRITE only: the remove checks that the key
		// names something and nothing more, on both legs.
		if err := setSettingErr(ctx, leg.settings, longKey, "v"); !errors.Is(err, issueops.ErrValidation) {
			t.Errorf("%s: a key past the column on the write = %v, want ErrValidation", leg.name, err)
		}
		if _, err := leg.settings.UnsetSetting(ctx, issueops.UnsetSettingRequest{Key: longKey}); err != nil {
			t.Errorf("%s: removing an over-long key = %v, want success: the remove carries no length bound", leg.name, err)
		}
	}
}

// servedSettings is the SUBJECT's settings role, which every case here drives.
func servedSettings(t *testing.T, e *servedEnv) issueops.WorkspaceConfig {
	t.Helper()
	settings, err := e.subject.WorkspaceConfig()
	if err != nil {
		t.Fatalf("WorkspaceConfig(): %v", err)
	}
	return settings
}

// setSettingErr is the error half of a write, for the arms that are about the
// refusal rather than the result.
func setSettingErr(ctx context.Context, settings issueops.WorkspaceConfig, key, value string) error {
	_, err := settings.SetSetting(ctx, issueops.SetSettingRequest{Key: key, Value: value})
	return err
}

// servedCustomTypeRows counts the projected table the write re-synchronizes.
func servedCustomTypeRows(t *testing.T, ctx context.Context, e *servedEnv) int {
	t.Helper()
	var rows int
	if err := e.queryScalar(ctx, "SELECT COUNT(*) FROM custom_types", nil, &rows); err != nil {
		t.Fatalf("count custom_types: %v", err)
	}
	return rows
}
