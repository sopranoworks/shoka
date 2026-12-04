package oauthstore

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// DERIVED: ends the look for a change that is not going to be made while another is held in its
// middle. A change that is not excluded is made at once; one that is has no answer however long
// it is given, so the look decides only how long the test takes.
const excludedLook = 500 * time.Millisecond

// A domain's consent is generated while its scope is narrowed. Held between its reading of the
// entry and its writing of it, the generation does not put back the scope it read.
func TestRegistrationChange_AConsentGeneratedMeanwhileKeepsTheNewScope(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRegistrationChange_AConsentGeneratedMeanwhileKeepsTheNewScope")()
	s, err := Open(filepath.Join(t.TempDir(), "oauth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	e, err := s.CreateRegistration(RegistrationModeDomain, "example.test", time.Now())
	if err != nil {
		t.Fatal(err)
	}

	held, release := make(chan struct{}), make(chan struct{})
	s.read = func() { s.read = nil; close(held); <-release }
	var consent string
	generated := make(chan error, 1)
	go func() {
		var err error
		consent, err = s.GenerateDomainConsent(e.ID)
		generated <- err
	}()
	<-held

	narrowed := make(chan error, 1)
	go func() {
		_, _, err := s.ChangeDomainRegistration(e.ID, func(e *RegistrationEntry) (bool, error) {
			changes := e.Scope != "namespace:x:r"
			e.Scope = "namespace:x:r"
			return changes, nil
		})
		narrowed <- err
	}()
	var nerr error
	answered := false
	select {
	case nerr = <-narrowed:
		answered = true
	case <-time.After(excludedLook):
	}
	close(release)
	if !answered {
		nerr = <-narrowed
	}
	if err := <-generated; err != nil {
		t.Fatalf("generate: %v", err)
	}
	if nerr != nil {
		t.Fatalf("narrow: %v", nerr)
	}
	got, err := s.GetRegistration(e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Scope != "namespace:x:r" {
		t.Errorf("the narrowed scope is gone: %q", got.Scope)
	}
	if got.ConsentValue() != consent {
		t.Errorf("the generated consent is gone: %q, generated %q", got.ConsentValue(), consent)
	}
}

// The other way round: a change of scope, held between its reading and its writing, does not
// lose a consent generated meanwhile, and the generation waits for it.
func TestRegistrationChange_AScopeChangeKeepsAConsentGeneratedMeanwhile(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRegistrationChange_AScopeChangeKeepsAConsentGeneratedMeanwhile")()
	s, err := Open(filepath.Join(t.TempDir(), "oauth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	e, err := s.CreateRegistration(RegistrationModeDomain, "example.test", time.Now())
	if err != nil {
		t.Fatal(err)
	}

	held, release := make(chan struct{}), make(chan struct{})
	s.read = func() { s.read = nil; close(held); <-release }
	changed := make(chan error, 1)
	go func() {
		_, _, err := s.ChangeDomainRegistration(e.ID, func(e *RegistrationEntry) (bool, error) {
			e.Scope = "namespace:x:r"
			return false, nil
		})
		changed <- err
	}()
	<-held

	var consent string
	generated := make(chan error, 1)
	go func() {
		var err error
		consent, err = s.GenerateDomainConsent(e.ID)
		generated <- err
	}()
	var gerr error
	answered := false
	select {
	case gerr = <-generated:
		answered = true
	case <-time.After(excludedLook):
	}
	close(release)
	if !answered {
		gerr = <-generated
	}
	if err := <-changed; err != nil {
		t.Fatalf("change: %v", err)
	}
	if gerr != nil {
		t.Fatalf("generate: %v", gerr)
	}
	got, err := s.GetRegistration(e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Scope != "namespace:x:r" || got.ConsentValue() != consent {
		t.Errorf("scope %q, consent %q; want the new scope and the generated consent %q", got.Scope, got.ConsentValue(), consent)
	}
}
