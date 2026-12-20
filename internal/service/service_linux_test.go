//go:build linux

package service

import (
	"strings"
	"testing"
)

func TestUnitText(t *testing.T) {
	u := UnitText("/opt/My Photos/googleunlimited", "/opt/My Photos")
	for _, want := range []string{`ExecStart="/opt/My Photos/googleunlimited" run`, "WorkingDirectory=/opt/My Photos", "Restart=on-failure", "WantedBy=default.target"} {
		if !strings.Contains(u, want) {
			t.Errorf("missing %q in\n%s", want, u)
		}
	}
}
