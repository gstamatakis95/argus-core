// Package plugins holds what is installed into an agent to work with Argus: a plugin for Claude Code, listed in
// .claude-plugin/marketplace.json, with the skill that other agents can read too.
package plugins

import (
	_ "embed"
)

// Skill is how an agent works with Argus, in the words of the plugin's SKILL.md. The agent test runs with it.
//
//go:embed argus-knowledge-base/skills/argus/SKILL.md
var Skill string
