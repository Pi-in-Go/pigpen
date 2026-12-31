package pitypesafe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// MockWeightsEnv makes the local Warden-S1 backend report ready with synthetic weights.
const MockWeightsEnv = "PI_WARDEN_S1_MOCK_WEIGHTS"

const (
	mlxModelRepo     = "DevMortimer/Warden-S1-752M-MLX-4bit"
	onnxModelRepo    = "DevMortimer/Warden-S1-752M-ONNX-Int4"
	mlxModelID       = "warden-s1-752m-mlx-q4"
	onnxModelID      = "warden-s1-752m-onnx-int4"
	mlxExpectedMiB   = 415.5
	onnxExpectedMiB  = 461.3
	mlxModelDirName  = "warden-s1-752m-mlx-4bit"
	onnxModelDirName = "warden-s1-752m-onnx-int4"
	// ReadyManifestFile is the manifest a completed download writes.
	ReadyManifestFile = "warden_s1_ready.json"
)

// WardenS1Credit is the attribution line shown by /typesafe model, /typesafe help, and status output.
const WardenS1Credit = "Warden-S1 (Apache-2.0) by @devmortimer · https://x.com/devmortimer · https://ryanjoshuagapac.com/writing/warden-s1"

// WardenS1Hint is shown once when a cloud key is missing or a cloud request hits a context limit or timeout.
const WardenS1Hint = "Hint: Local 128K-context noul, choice, and score evaluations run offline in <1 GB RAM with no API key via warden-s1 (/typesafe model download)."

// WardenS1Status is the state of the local Warden-S1 model on disk.
type WardenS1Status struct {
	State            string
	Runtime          string
	RepoID           string
	ModelID          string
	ExpectedMiB      float64
	ModelDir         string
	ModelsRoot       string
	Ready            bool
	Installed        bool
	Incomplete       bool
	DownloadedBytes  int64
	TotalBytes       int64
	ManifestFiles    int
	Diagnostic       string
	Platform         string
	Arch             string
	RequestedRuntime string
}

type readyManifest struct {
	Version      int    `json:"version"`
	Runtime      string `json:"runtime"`
	RepoID       string `json:"repoId"`
	ModelID      string `json:"modelId"`
	DownloadedAt string `json:"downloadedAt"`
	TotalBytes   int64  `json:"totalBytes"`
	Files        []struct {
		Path   string `json:"path"`
		Bytes  int64  `json:"bytes"`
		SHA256 string `json:"sha256"`
	} `json:"files"`
}

// ResolveCacheRoot is where Warden-S1 weights and runtimes live: PI_WARDEN_CACHE_DIR, else ~/.cache/pi-warden.
func ResolveCacheRoot() string {
	if v := strings.TrimSpace(os.Getenv("PI_WARDEN_CACHE_DIR")); v != "" {
		return expandTilde(v)
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "pi-warden")
}

// ResolveModelsRoot is the directory holding model directories.
func ResolveModelsRoot() string { return filepath.Join(ResolveCacheRoot(), "models") }

// ResolveModelDir is the directory of one runtime's weights.
func ResolveModelDir(runtimeName string) string {
	name := onnxModelDirName
	if runtimeName == "mlx" {
		name = mlxModelDirName
	}
	return filepath.Join(ResolveModelsRoot(), name)
}

// SelectWardenS1Runtime picks the local runtime: MLX on Apple Silicon, ONNX elsewhere.
func SelectWardenS1Runtime() (runtimeName, repoID, modelID string, expectedMiB float64, diagnostic string) {
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		return "mlx", mlxModelRepo, mlxModelID, mlxExpectedMiB, ""
	}
	return "onnx", onnxModelRepo, onnxModelID, onnxExpectedMiB, ""
}

func readReadyManifest(modelDir, runtimeName, repoID string) *readyManifest {
	path := filepath.Join(modelDir, ReadyManifestFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m readyManifest
	if json.Unmarshal(data, &m) != nil {
		return nil
	}
	if m.Version != 1 || m.Runtime != runtimeName || m.RepoID != repoID {
		return nil
	}
	if m.ModelID == "" || m.DownloadedAt == "" || m.TotalBytes < 0 || len(m.Files) == 0 {
		return nil
	}
	for _, f := range m.Files {
		if f.Path == "" || strings.Contains(f.Path, "\\") || filepath.IsAbs(f.Path) || f.Bytes < 0 || len(f.SHA256) != 64 {
			return nil
		}
	}
	return &m
}

func listFiles(dir string) map[string]int64 {
	out := map[string]int64{}
	var walk func(prefix string)
	walk = func(prefix string) {
		entries, err := os.ReadDir(filepath.Join(dir, filepath.FromSlash(prefix)))
		if err != nil {
			return
		}
		for _, e := range entries {
			rel := e.Name()
			if prefix != "" {
				rel = prefix + "/" + e.Name()
			}
			if e.IsDir() {
				walk(rel)
				continue
			}
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				out[rel] = info.Size()
			}
		}
	}
	walk("")
	return out
}

// GetWardenS1Status reports the local model's state on disk.
func GetWardenS1Status() WardenS1Status {
	runtimeName, repoID, modelID, expectedMiB, diagnostic := SelectWardenS1Runtime()
	modelsRoot := ResolveModelsRoot()
	dirName := onnxModelDirName
	if runtimeName == "mlx" {
		dirName = mlxModelDirName
	}
	modelDir := filepath.Join(modelsRoot, dirName)
	manifest := readReadyManifest(modelDir, runtimeName, repoID)
	files := listFiles(modelDir)
	delete(files, ".download.lock")
	parts := 0
	var downloaded int64
	installed := false
	manifestFiles := 0
	if manifest != nil {
		manifestFiles = len(manifest.Files)
		complete := true
		for _, f := range manifest.Files {
			full := filepath.Join(modelDir, filepath.FromSlash(f.Path))
			info, err := os.Stat(full)
			if err != nil || info.Size() != f.Bytes {
				complete = false
				if err == nil {
					downloaded += info.Size()
				}
				continue
			}
			downloaded += f.Bytes
		}
		installed = complete
	} else {
		for rel, size := range files {
			if strings.HasSuffix(rel, ".part") {
				parts++
				downloaded += size
				continue
			}
			if rel != ReadyManifestFile {
				downloaded += size
			}
		}
	}
	if manifest != nil {
		for rel := range files {
			if strings.HasSuffix(rel, ".part") {
				parts++
				downloaded += files[rel]
			}
		}
	}
	incomplete := (!installed && (parts > 0 || downloaded > 0)) || (installed && parts > 0)
	ready := installed && parts == 0 && diagnostic == ""
	state := "not_downloaded"
	switch {
	case ready:
		state = "ready"
	case installed:
		state = "runtime_missing"
	case diagnostic != "":
		state = "unsupported"
	case incomplete:
		state = "incomplete"
	}
	total := int64(expectedMiB * 1024 * 1024)
	if manifest != nil {
		total = manifest.TotalBytes
	}
	return WardenS1Status{
		State:            state,
		Runtime:          runtimeName,
		RepoID:           repoID,
		ModelID:          modelID,
		ExpectedMiB:      expectedMiB,
		ModelDir:         modelDir,
		ModelsRoot:       modelsRoot,
		Ready:            ready,
		Installed:        installed,
		Incomplete:       incomplete,
		DownloadedBytes:  downloaded,
		TotalBytes:       total,
		ManifestFiles:    manifestFiles,
		Diagnostic:       diagnostic,
		Platform:         runtime.GOOS,
		Arch:             runtime.GOARCH,
		RequestedRuntime: "auto",
	}
}

// WardenS1Ready reports whether the local backend can answer requests: synthetic weights requested, or the
// model is installed and verified on disk.
func WardenS1Ready() (ready bool, modelDir, diagnostic string) {
	if os.Getenv(MockWeightsEnv) == "1" {
		return true, ResolveModelDir(selectRuntimeName()), ""
	}
	status := GetWardenS1Status()
	return status.Ready, status.ModelDir, status.Diagnostic
}

func selectRuntimeName() string {
	name, _, _, _, _ := SelectWardenS1Runtime()
	return name
}
