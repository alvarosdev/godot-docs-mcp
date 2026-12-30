package scripts

import (
	"archive/zip"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Runs the real script with a fake download and a fake pandoc that fails on
// one file, after writing part of the output like the real one can do.
func TestGenerateDocs_KeepsSourceWhenConversionFails(t *testing.T) {
	for _, tool := range []string{"bash", "unzip", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	script, err := filepath.Abs("generate-docs.sh")
	require.NoError(t, err)
	work, bin := t.TempDir(), t.TempDir()

	archive := filepath.Join(work, "source.zip")
	file, err := os.Create(archive)
	require.NoError(t, err)
	writer := zip.NewWriter(file)
	for name, content := range map[string]string{"good.rst": "GOOD", "broken.rst": "BROKEN"} {
		entry, err := writer.Create("godot-docs-4.8/classes/" + name)
		require.NoError(t, err)
		_, err = entry.Write([]byte(content + "\n"))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	require.NoError(t, file.Close())

	for name, body := range map[string]string{
		"curl":   `for last; do :; done; cp "$SOURCE_ZIP" "$last"`,
		"pandoc": `input=$(cat); echo "converted $input"; [ "$input" != BROKEN ]`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755))
	}

	cmd := exec.Command("bash", script, "4.8")
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "SOURCE_ZIP="+archive)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))

	classes := filepath.Join(work, "docs", "4.8", "classes")
	converted, err := os.ReadFile(filepath.Join(classes, "good.md"))
	require.NoError(t, err)
	assert.Equal(t, "converted GOOD\n", string(converted))
	assert.NoFileExists(t, filepath.Join(classes, "good.rst"))

	source, err := os.ReadFile(filepath.Join(classes, "broken.rst"))
	require.NoError(t, err, "a file that fails must keep its source")
	assert.Equal(t, "BROKEN\n", string(source))
	assert.NoFileExists(t, filepath.Join(classes, "broken.md"))
	assert.Contains(t, string(output), "[SKIP]")
}
