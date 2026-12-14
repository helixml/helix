package types

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseSandboxMaxSandboxes(t *testing.T) {
	tests := []struct {
		value string
		want  int
		ok    bool
	}{
		{value: "", want: 0, ok: true},
		{value: " 1 ", want: 1, ok: true},
		{value: "20", want: 20, ok: true},
		{value: "0", want: 0, ok: true},
		{value: "-1", want: -1, ok: true},
		{value: "-2", want: 0, ok: false},
		{value: "invalid", want: 0, ok: false},
	}

	for _, test := range tests {
		got, ok := ParseSandboxMaxSandboxes(test.value)
		assert.Equal(t, test.want, got, test.value)
		assert.Equal(t, test.ok, ok, test.value)
	}
}

func TestParseSandboxPlacementDisabled(t *testing.T) {
	tests := []struct {
		value string
		want  bool
		ok    bool
	}{
		{value: "", want: false, ok: true},
		{value: "false", want: false, ok: true},
		{value: "0", want: false, ok: true},
		{value: " true ", want: true, ok: true},
		{value: "1", want: true, ok: true},
		{value: "yes", want: true, ok: false}, // fail closed
	}
	for _, test := range tests {
		got, ok := ParseSandboxPlacementDisabled(test.value)
		assert.Equal(t, test.want, got, test.value)
		assert.Equal(t, test.ok, ok, test.value)
	}
}

func TestSandboxPlacementOptOut(t *testing.T) {
	versions := []byte(`{"ubuntu":"abc"}`)
	base := func() *SandboxInstance {
		return &SandboxInstance{GPUVendor: "nvidia", DesktopVersions: versions, MaxSandboxes: -1}
	}

	enabled := base()
	assert.True(t, enabled.AcceptsNewSandboxes())
	assert.True(t, enabled.EligibleForPlacement("ubuntu", true))
	assert.True(t, enabled.EligibleForPlacement("ubuntu", false))

	admin := base()
	admin.SandboxPlacementDisabled = true
	assert.False(t, admin.AcceptsNewSandboxes())
	assert.False(t, admin.EligibleForPlacement("ubuntu", true))
	assert.False(t, admin.EligibleForPlacement("ubuntu", false))

	runner := base()
	runner.SandboxPlacementDisabledByRunner = true
	assert.False(t, runner.AcceptsNewSandboxes())
	assert.False(t, runner.EligibleForPlacement("ubuntu", false))

	// The opt-out is not capacity: MAX_SANDBOXES semantics are unchanged.
	for _, maxSandboxes := range []int{-1, 0, 1} {
		s := base()
		s.MaxSandboxes = maxSandboxes
		s.ActiveSandboxes = 0
		assert.False(t, s.AtCapacity(), maxSandboxes)
		s.SandboxPlacementDisabled = true
		assert.False(t, s.AtCapacity(), "opt-out must not masquerade as full")
	}
}
