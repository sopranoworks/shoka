package main

// A project that is broken is there: recover_project says it could not recover it, and delete_project
// removes it. Neither answers "project not found".

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
)

func TestMCPTruth_AProjectWithoutItsRepositoryIsThere(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPTruth_AProjectWithoutItsRepositoryIsThere")()
	cs, _, dir := resultsSession(t)
	assert.NoError(t, os.RemoveAll(filepath.Join(dir, surfaceNS, surfaceProj, ".git")))

	rec := call(t, cs, "recover_project", args(nil))
	assert.True(t, rec.IsError)
	assert.True(t, strings.HasPrefix(resultText(rec), "could not recover ns/proj: "), resultText(rec))

	del := call(t, cs, "delete_project", args(nil))
	assert.False(t, del.IsError, resultText(del))
	assert.Equal(t, "deleted ns/proj", resultText(del))
	assert.NoDirExists(t, filepath.Join(dir, surfaceNS, surfaceProj))

	again := call(t, cs, "delete_project", args(nil))
	assert.True(t, again.IsError, resultText(again))
}
