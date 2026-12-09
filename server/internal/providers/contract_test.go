package providers

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/protocol"
)

func jsonFields(v any) []string {
	var out []string
	ty := reflect.TypeOf(v)
	for i := range ty.NumField() {
		if n := strings.Split(ty.Field(i).Tag.Get("json"), ",")[0]; n != "-" {
			out = append(out, n)
		}
	}
	return out
}

// TestProvidersMatchTheContract: the JSON of the editor's routes is the Studio's (host-seam.json of the studio pin).
func TestProvidersMatchTheContract(t *testing.T) {
	s, err := protocol.Pinned()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		got  []string
		want []string
	}{
		{"State", jsonFields(State{}), s.PiProvidersState},
		{"Provider", jsonFields(Provider{}), s.PiProvider},
		{"SaveInput", jsonFields(SaveInput{}), s.PiProviderSave},
		{"TestInput", jsonFields(TestInput{}), s.PiProviderTestInput},
		{"TestResult", jsonFields(TestResult{}), s.PiProviderTestResult},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s: Go %v, contract %v", c.name, c.got, c.want)
		}
	}
	routes := map[string]bool{}
	for _, r := range s.Routes {
		routes[r.Key()] = true
	}
	for _, k := range []string{"GET /me/agents/pi/providers", "POST /me/agents/pi/providers/test", "PUT /me/agents/pi/providers/:pid",
		"DELETE /me/agents/pi/providers/:pid", "PUT /me/agents/pi/default", "POST /me/agents/pi/apply"} {
		if !routes[k] {
			t.Errorf("route %s is not in the contract", k)
		}
	}
}
