// Package campaign handles loading campaign configuration and rendering
// the templated email body for each recipient.
package campaign

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Campaign holds the static configuration for a single email campaign.
type Campaign struct {
	Title        string `yaml:"title"`
	BodyTemplate string `yaml:"body"`
}

// Load reads and parses a YAML campaign config file at path.
func Load(path string) (*Campaign, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("campaign: read %s: %w", path, err)
	}

	var c Campaign
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("campaign: parse %s: %w", path, err)
	}

	return &c, nil
}
