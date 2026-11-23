//go:build devtool

package main

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
)

// TestOnlyTheScopesThatPromiseNoBackendStartTheirUnitsHermetic: the marker that makes every
// backend-reaching test head refuse is the orchestrator's to set, and it is set for exactly the
// scopes that deselect the ladder rows. Every scope is asked, so a scope added tomorrow is
// non-hermetic until someone decides otherwise here.
func TestOnlyTheScopesThatPromiseNoBackendStartTheirUnitsHermetic(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOnlyTheScopesThatPromiseNoBackendStartTheirUnitsHermetic")()
	want := map[string]bool{"hermetic": true, "changed": true}
	for _, sc := range scopes {
		assert.Equal(t, want[sc.Name], scopeIsHermetic(sc.Name), "scope %q", sc.Name)
	}
	for name := range want {
		_, ok := scopeByName(name)
		assert.True(t, ok, "%q must still be a scope", name)
	}
}

// TestAUnitsEnvironmentCarriesTheMarkerIffThePlanMarkedItHermetic: an operator's exported
// value is removed, not honoured, so neither a live row can be made to refuse nor a hermetic
// unit be made to run unmarked from the outside.
func TestAUnitsEnvironmentCarriesTheMarkerIffThePlanMarkedItHermetic(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAUnitsEnvironmentCarriesTheMarkerIffThePlanMarkedItHermetic")()
	marker := livegate.ScopeEnv + "=" + livegate.HermeticScope
	base := []string{"PATH=/bin", livegate.ScopeEnv + "=live", "HOME=/h"}

	plain := unitEnviron(base, Unit{})
	assert.NotContains(t, plain, marker)
	assert.NotContains(t, plain, livegate.ScopeEnv+"=live", "an exported value is removed")
	assert.Equal(t, []string{"PATH=/bin", "HOME=/h"}, plain)

	marked := markHermetic([]Unit{{Name: "a"}, {Name: "b"}})
	for _, u := range marked {
		env := unitEnviron([]string{"PATH=/bin"}, u)
		assert.Equal(t, []string{"PATH=/bin", marker}, env, u.Name)
	}
	assert.False(t, (Unit{Name: "a"}).Hermetic, "markHermetic copies; it does not mark the planner's slice")
}
