package helm

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// extractTGZ unpacks a gzipped tar archive into destDir.
//
// Chart dependencies are sometimes vendored under charts/ as .tgz rather than as
// directories; they have to be expanded before their values can be rewritten.
func extractTGZ(archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("failed to read %s as gzip: %w", archivePath, err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}

		target, err := safeJoin(destDir, header.Name)
		if err != nil {
			return fmt.Errorf("%s: %w", archivePath, err)
		}

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := writeFile(tr, target, header.FileInfo().Mode()); err != nil {
				return err
			}
		}
		// Other entry types (symlinks, devices) have no place in a chart archive
		// and are skipped rather than trusted.
	}
}

func writeFile(r io.Reader, path string, mode os.FileMode) error {
	out, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer out.Close()

	// Bound the copy so a malformed archive cannot exhaust disk.
	if _, err := io.Copy(out, io.LimitReader(r, maxArchiveFileSize)); err != nil {
		return err
	}
	return nil
}

// maxArchiveFileSize caps a single extracted file at 512MB, far above any
// legitimate chart file.
const maxArchiveFileSize = 512 << 20

// safeJoin resolves name inside root, rejecting paths that would escape it.
func safeJoin(root, name string) (string, error) {
	cleaned := filepath.Clean(filepath.Join(root, name))
	prefix := filepath.Clean(root) + string(os.PathSeparator)
	if cleaned != filepath.Clean(root) && !strings.HasPrefix(cleaned, prefix) {
		return "", fmt.Errorf("archive entry %q escapes the destination directory", name)
	}
	return cleaned, nil
}

// expandVendoredArchives replaces every .tgz directly under chartsDir with its
// extracted directory, so subcharts can be inspected and rewritten.
func expandVendoredArchives(chartsDir string) error {
	entries, err := os.ReadDir(chartsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".tgz") {
			continue
		}
		archive := filepath.Join(chartsDir, entry.Name())
		if err := extractTGZ(archive, chartsDir); err != nil {
			return err
		}
		// The expanded directory now supersedes the archive; leaving both would
		// make helm package embed the subchart twice.
		if err := os.Remove(archive); err != nil {
			return err
		}
	}
	return nil
}

// subchartDirs lists the directories under charts/ that hold a chart.
func subchartDirs(chartsDir string) ([]string, error) {
	entries, err := os.ReadDir(chartsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var dirs []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(chartsDir, entry.Name())
		if _, err := os.Stat(filepath.Join(dir, chartFileName)); err != nil {
			continue
		}
		dirs = append(dirs, dir)
	}
	return dirs, nil
}
