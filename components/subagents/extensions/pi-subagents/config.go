package pi_subagents

// The extension's optional config file (`<agent dir>/extensions/subagent/config.json`): the keys the port reads
// (`enableSlashCommands`) and the three settings v0.91 removed (`toolActivation`, `toolDescriptionMode`, `waitTool`),
// whose presence fails the config with a message naming what replaced them (src/extension/config.ts).

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

type extensionConfig struct {
	enableSlashCommands bool
	issue               string
}

var removedConfigKeys = []struct {
	key         string
	replacement string
}{
	{"toolActivation", "the core subagent tools are always declared and the rare ones load through tool search"},
	{"toolDescriptionMode", "tool descriptions are fixed"},
	{"waitTool", "use subagent_wait"},
}

// extensionConfigPath is the original's getConfigPath: `<agent dir>/extensions/subagent/config.json`.
func extensionConfigPath() string {
	return filepath.Join(agentDir(), "extensions", "subagent", "config.json")
}

// loadExtensionConfig reads the config file. A missing file is the defaults; a file with a removed key is an error
// naming the replacement (the upstream load fails closed on those keys), and any other read/parse error is reported as
// the issue too so no setting is silently ignored.
func loadExtensionConfig() extensionConfig {
	cfg := extensionConfig{enableSlashCommands: true}
	path := extensionConfigPath()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return cfg
		}
		return cfg // an unreadable config is ignored, as upstream loadConfig catches it
	}
	value, err := parseJSON(data)
	if err != nil {
		return cfg
	}
	obj, ok := value.(*jsObject)
	if !ok {
		return cfg
	}
	// v0.91 fails closed on the three removed settings, naming what replaces them.
	for _, removed := range removedConfigKeys {
		if _, present := obj.get(removed.key); present {
			cfg.issue = fmt.Sprintf("config.%s was removed: %s. Delete the key.", removed.key, removed.replacement)
			return cfg
		}
	}
	if raw, present := obj.get("enableSlashCommands"); present {
		if b, isBool := raw.(bool); isBool {
			cfg.enableSlashCommands = b
		}
	}
	return cfg
}
