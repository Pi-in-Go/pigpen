package sessionmarkdownlog

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	logFileMode = os.FileMode(0o600)
	logDirMode  = os.FileMode(0o700)
)

// ensureSafeTarget validates that path does not traverse or land on a symlink or
// directory, and ensures its parent directory exists with 0700 permissions.
func ensureSafeTarget(path string) error {
	clean := filepath.Clean(path)
	if clean == "" || clean == "." {
		return fmt.Errorf("empty log path")
	}
	if info, err := os.Lstat(clean); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to write through symlink: %s", clean)
		}
		if info.IsDir() {
			return fmt.Errorf("log path is a directory: %s", clean)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat %s: %w", clean, err)
	}

	parent := filepath.Dir(clean)
	if err := os.MkdirAll(parent, logDirMode); err != nil {
		return fmt.Errorf("create log directory %s: %w", parent, err)
	}
	return nil
}

// appendLog opens path in append-only mode (creating it with 0600 if absent).
// When the file is newly created or empty, header is written before body.
func appendLog(path, header, body string) (wroteHeader bool, err error) {
	if err := ensureSafeTarget(path); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, logFileMode)
	if err != nil {
		return false, fmt.Errorf("open log %s: %w", path, err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("close log %s: %w", path, cerr)
		}
	}()

	info, err := f.Stat()
	if err != nil {
		return false, fmt.Errorf("stat open log %s: %w", path, err)
	}
	if info.Size() == 0 {
		// Ensure exact 0600 permissions even if process umask differs.
		_ = f.Chmod(logFileMode)
		if header != "" {
			if _, err := f.WriteString(header); err != nil {
				return false, fmt.Errorf("write header to %s: %w", path, err)
			}
			wroteHeader = true
		}
	}
	if body != "" {
		if _, err := f.WriteString(body); err != nil {
			return wroteHeader, fmt.Errorf("append to %s: %w", path, err)
		}
	}
	return wroteHeader, nil
}

// writeAtomicSnapshot writes content safely via a 0600 temp file in the target
// directory followed by fsync and atomic rename.
func writeAtomicSnapshot(path, content string) (err error) {
	if err := ensureSafeTarget(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".mdlog-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp export file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(logFileMode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp export file: %w", err)
	}
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write export %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync export %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close export %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename export to %s: %w", path, err)
	}
	cleanup = false
	return nil
}

// resolveUserPath expands a leading ~/ and resolves relative paths against cwd.
func resolveUserPath(raw, cwd string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	if !filepath.IsAbs(p) {
		if strings.TrimSpace(cwd) != "" {
			p = filepath.Join(cwd, p)
		} else if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
	}
	return filepath.Clean(p)
}

func defaultLogPath(cwd, sessionID string) string {
	base := strings.TrimSpace(cwd)
	if base == "" {
		if abs, err := filepath.Abs("."); err == nil {
			base = abs
		} else {
			base = "."
		}
	}
	safeID := sanitizeFilenameComponent(sessionID)
	if safeID != "" {
		if len(safeID) > 12 {
			safeID = safeID[:12]
		}
		return filepath.Join(base, fmt.Sprintf("session-%s.md", safeID))
	}
	return filepath.Join(base, "session-log.md")
}

func sanitizeFilenameComponent(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}
