// Package plugins holds what is installed into an agent to work with Argus: a plugin for Claude Code, listed in
// .claude-plugin/marketplace.json, with a skill that other agents can read too and commands for people.
package plugins

import (
	"embed"
)

// Skill is how an agent works with Argus, in the words of the plugin's SKILL.md. The agent test runs with it.
//
//go:embed argus-knowledge-base/skills/argus/SKILL.md
var Skill string

// Skills are all skills of the plugin: how to work with Argus, and the commands that a person starts by name.
//
//go:embed argus-knowledge-base/skills
var Skills embed.FS
