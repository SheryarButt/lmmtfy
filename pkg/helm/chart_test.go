package helm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadMetadata(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, chartFileName), `apiVersion: v2
name: appchart
version: 2.1.0
appVersion: "1.9"
type: application
dependencies:
  - name: libchart
    version: "1.0.*"
    repository: https://charts.example.com
    condition: libchart.enabled
    alias: lib
`)

	meta, err := LoadMetadata(dir)
	if err != nil {
		t.Fatalf("LoadMetadata failed: %v", err)
	}

	if meta.Name != "appchart" || meta.Version != "2.1.0" {
		t.Errorf("got %s:%s, want appchart:2.1.0", meta.Name, meta.Version)
	}
	if meta.AppVersion != "1.9" {
		t.Errorf("AppVersion = %q, want 1.9", meta.AppVersion)
	}
	if len(meta.Dependencies) != 1 {
		t.Fatalf("expected 1 dependency, got %d", len(meta.Dependencies))
	}
	dep := meta.Dependencies[0]
	if dep.Name != "libchart" || dep.Version != "1.0.*" {
		t.Errorf("unexpected dependency %+v", dep)
	}
	// An aliased dependency occupies the alias directory under charts/.
	if got := dep.DirName(); got != "lib" {
		t.Errorf("DirName() = %q, want lib", got)
	}
}

func TestDependencyDirNameFallsBackToName(t *testing.T) {
	if got := (Dependency{Name: "libchart"}).DirName(); got != "libchart" {
		t.Errorf("DirName() = %q, want libchart", got)
	}
}

func TestLoadMetadataRequiresName(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, chartFileName), "apiVersion: v2\nversion: 1.0.0\n")

	if _, err := LoadMetadata(dir); err == nil {
		t.Error("expected an error when the chart name is missing")
	}
}

func TestRepointDependenciesPreservesEveryOtherField(t *testing.T) {
	// The old implementation re-marshalled Chart.yaml from a four-field struct,
	// discarding everything else. Nothing outside the repointed values may move.
	content := `apiVersion: v2
name: appchart
version: 2.1.0
appVersion: "latest"
description: A parent chart
home: https://example.com
icon: https://example.com/icon.png
type: application
kubeVersion: ">=1.19.0-0"
keywords:
  - monitoring
maintainers:
  - name: someone
    email: someone@example.com
sources:
  - https://github.com/example/app
annotations:
  category: Monitoring
dependencies:
  # the shared library
  - name: libchart
    version: "1.0.*"
    repository: https://charts.example.com
    condition: libchart.enabled
    tags:
      - shared
    import-values:
      - child: shared
        parent: shared
`

	got, skipped, err := RepointDependencies(content, map[int]DependencyUpdate{
		0: {Repository: "oci://registry.internal/charts", Version: "1.0.0"},
	})
	if err != nil {
		t.Fatalf("RepointDependencies failed: %v", err)
	}
	if len(skipped) != 0 {
		t.Errorf("nothing should be skipped, got %v", skipped)
	}

	want := strings.Replace(content, `    version: "1.0.*"
    repository: https://charts.example.com`, `    version: "1.0.0"
    repository: oci://registry.internal/charts`, 1)

	if got != want {
		t.Errorf("got:\n%s\n\nwant:\n%s", got, want)
	}
}

func TestRepointDependenciesReportsDependenciesWithoutARepository(t *testing.T) {
	// A dependency with no repository field has no value to replace; it is
	// expected to be vendored under charts/.
	content := `apiVersion: v2
name: appchart
version: 1.0.0
dependencies:
  - name: vendored
    version: 1.0.0
`

	got, skipped, err := RepointDependencies(content, map[int]DependencyUpdate{
		0: {Repository: "oci://registry.internal/charts"},
	})
	if err != nil {
		t.Fatalf("RepointDependencies failed: %v", err)
	}
	if len(skipped) != 1 || skipped[0] != "vendored" {
		t.Errorf("skipped = %v, want [vendored]", skipped)
	}
	if got != content {
		t.Errorf("content should be unchanged, got:\n%s", got)
	}
}

func TestRepointDependenciesQuotesNumericVersions(t *testing.T) {
	content := `apiVersion: v2
name: appchart
version: 1.0.0
dependencies:
  - name: libchart
    version: "1.0.*"
    repository: https://charts.example.com
`
	// An unquoted 1.10 would decode as the number 1.1.
	got, _, err := RepointDependencies(content, map[int]DependencyUpdate{
		0: {Version: "1.10"},
	})
	if err != nil {
		t.Fatalf("RepointDependencies failed: %v", err)
	}
	if !strings.Contains(got, `version: "1.10"`) {
		t.Errorf("expected the version to stay quoted, got:\n%s", got)
	}
}

func TestRepointDependenciesWithoutUpdatesIsANoOp(t *testing.T) {
	content := "apiVersion: v2\nname: appchart\nversion: 1.0.0\n"
	got, skipped, err := RepointDependencies(content, nil)
	if err != nil {
		t.Fatalf("RepointDependencies failed: %v", err)
	}
	if got != content || skipped != nil {
		t.Errorf("expected no change, got %q / %v", got, skipped)
	}
}

func TestRepointDependenciesRejectsOutOfRangeIndex(t *testing.T) {
	content := `apiVersion: v2
name: appchart
version: 1.0.0
dependencies:
  - name: libchart
    version: 1.0.0
    repository: https://charts.example.com
`
	if _, _, err := RepointDependencies(content, map[int]DependencyUpdate{5: {Version: "2.0.0"}}); err == nil {
		t.Error("expected an error for an out-of-range dependency index")
	}
}

func TestRemoveLockIsForgivingWhenAbsent(t *testing.T) {
	dir := t.TempDir()
	if err := removeLock(dir); err != nil {
		t.Errorf("removeLock on a chart without a lock failed: %v", err)
	}

	lock := filepath.Join(dir, lockFileName)
	write(t, lock, "dependencies: []\n")
	if err := removeLock(dir); err != nil {
		t.Fatalf("removeLock failed: %v", err)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Error("expected the lock file to be removed")
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
