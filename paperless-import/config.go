package main

import (
	"errors"
	"fmt"
	"net/mail"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Gmail struct {
		SourceLabel   string `yaml:"source_label"`
		ImportedLabel string `yaml:"imported_label"`
		PageLimit     int    `yaml:"page_limit"`
	} `yaml:"gmail"`
	Paperless struct {
		URL        string   `yaml:"url"`
		TokenEnv   string   `yaml:"token_env"`
		APIVersion string   `yaml:"api_version"`
		Tags       []string `yaml:"tags"`
		Duplicate  string   `yaml:"duplicate_tag"`
		Token      string   `yaml:"-"`
	} `yaml:"paperless"`
	Rules   []MatchingRule `yaml:"rules"`
	Storage struct {
		DownloadDir string `yaml:"download_dir"`
	} `yaml:"storage"`
	State struct {
		Database string `yaml:"database"`
	} `yaml:"state"`
	Runtime struct {
		PollIntervalSeconds int `yaml:"poll_interval_seconds"`
		TaskTimeoutSeconds  int `yaml:"task_timeout_seconds"`
		HTTPTimeoutSeconds  int `yaml:"http_timeout_seconds"`
	} `yaml:"runtime"`
}

type MatchingRule struct {
	From             string         `yaml:"from"`
	FromNameContains string         `yaml:"from_name_contains"`
	Correspondent    string         `yaml:"correspondent"`
	DocumentType     string         `yaml:"document_type"`
	Tags             []string       `yaml:"tags"`
	CustomFields     map[string]any `yaml:"custom_fields"`
}

func loadConfig(path string) (Config, error) {
	var c Config
	resolved, err := expandPath(path)
	if err != nil {
		return c, err
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return c, fmt.Errorf("read config %s: %w", resolved, err)
	}
	if err := yaml.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("parse config: %w", err)
	}
	if c.Gmail.SourceLabel == "" || c.Gmail.ImportedLabel == "" || c.Paperless.URL == "" {
		return c, errors.New("config must set gmail.source_label, gmail.imported_label, and paperless.url")
	}
	if c.Gmail.SourceLabel == c.Gmail.ImportedLabel {
		return c, errors.New("gmail.source_label and gmail.imported_label must be different")
	}
	seenMatchers := make(map[string]bool, len(c.Rules))
	for i := range c.Rules {
		rule := &c.Rules[i]
		rule.From = strings.TrimSpace(rule.From)
		if rule.From != "" {
			address, err := mail.ParseAddress(rule.From)
			if err != nil || address.Address == "" {
				return c, fmt.Errorf("rules[%d].from must be a valid sender email address", i)
			}
			rule.From = strings.ToLower(address.Address)
		}
		rule.FromNameContains = strings.TrimSpace(rule.FromNameContains)
		if rule.From == "" && rule.FromNameContains == "" {
			return c, fmt.Errorf("rules[%d] must set from, from_name_contains, or both", i)
		}
		rule.Correspondent = strings.TrimSpace(rule.Correspondent)
		rule.DocumentType = strings.TrimSpace(rule.DocumentType)
		for j := range rule.Tags {
			rule.Tags[j] = strings.TrimSpace(rule.Tags[j])
		}
		rule.Tags = uniqueStrings(rule.Tags)
		if len(rule.CustomFields) > 0 {
			fields := make(map[string]any, len(rule.CustomFields))
			for name, value := range rule.CustomFields {
				name = strings.TrimSpace(name)
				if name == "" {
					return c, fmt.Errorf("rules[%d].custom_fields contains an empty field name", i)
				}
				if _, exists := fields[name]; exists {
					return c, fmt.Errorf("rules[%d].custom_fields contains duplicate field %q", i, name)
				}
				fields[name] = value
			}
			rule.CustomFields = fields
		}
		if rule.Correspondent == "" && rule.DocumentType == "" && len(rule.Tags) == 0 && len(rule.CustomFields) == 0 {
			return c, fmt.Errorf("rules[%d] must set correspondent, document_type, tags, or custom_fields", i)
		}
		matcher := strings.ToLower(rule.From) + "\x00" + strings.ToLower(rule.FromNameContains)
		if seenMatchers[matcher] {
			return c, fmt.Errorf("duplicate matching rule for from %q and sender name containing %q", rule.From, rule.FromNameContains)
		}
		seenMatchers[matcher] = true
	}
	if c.Paperless.TokenEnv == "" {
		c.Paperless.TokenEnv = "PAPERLESS_TOKEN"
	}
	c.Paperless.Token = os.Getenv(c.Paperless.TokenEnv)
	if c.Paperless.Token == "" {
		return c, fmt.Errorf("set the Paperless API token in $%s", c.Paperless.TokenEnv)
	}
	if c.Gmail.PageLimit <= 0 {
		c.Gmail.PageLimit = 1000
	}
	if c.Paperless.APIVersion == "" {
		c.Paperless.APIVersion = "10"
	}
	if len(c.Paperless.Tags) == 0 {
		c.Paperless.Tags = []string{"inbox", "gmail"}
	}
	for i := range c.Paperless.Tags {
		c.Paperless.Tags[i] = strings.TrimSpace(c.Paperless.Tags[i])
	}
	c.Paperless.Tags = uniqueStrings(c.Paperless.Tags)
	if c.Paperless.Duplicate == "" {
		c.Paperless.Duplicate = "duplicate"
	}
	c.Paperless.Duplicate = strings.TrimSpace(c.Paperless.Duplicate)
	if c.Runtime.PollIntervalSeconds <= 0 {
		c.Runtime.PollIntervalSeconds = 10
	}
	if c.Runtime.TaskTimeoutSeconds <= 0 {
		c.Runtime.TaskTimeoutSeconds = 1800
	}
	if c.Runtime.HTTPTimeoutSeconds <= 0 {
		c.Runtime.HTTPTimeoutSeconds = 60
	}
	if c.Storage.DownloadDir == "" {
		root := os.Getenv("XDG_DATA_HOME")
		if root == "" {
			home, _ := os.UserHomeDir()
			root = filepath.Join(home, ".local", "share")
		}
		c.Storage.DownloadDir = filepath.Join(root, "toolshed", "paperless-import", "downloads")
	}
	if c.State.Database == "" {
		root := os.Getenv("XDG_STATE_HOME")
		if root == "" {
			home, _ := os.UserHomeDir()
			root = filepath.Join(home, ".local", "state")
		}
		c.State.Database = filepath.Join(root, "toolshed", "paperless-import", "import-state.sqlite3")
	}
	return c, nil
}

func expandPath(path string) (string, error) {
	path = os.ExpandEnv(path)
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, strings.TrimPrefix(path, "~/"))
	}
	return filepath.Abs(path)
}
