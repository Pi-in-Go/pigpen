#!/usr/bin/env python3
"""Validates extensions/pi-subagents/tooldefs.json: the eight v0.91.0 core tool definitions (description and JSON Schema).

The v0.73.1 oracle under port/oracle/ and its recorded golden/ request cannot generate the v0.91.0 schemas: that tool
surface was replaced by the typed core tools in upstream src/tools/core-tools.ts. tooldefs.json was updated by hand from
that commit (ada4dc147625ea31552940842c69357b9e1c5483) and is covered by the Go extension tests.
"""
import json, os, sys
here = os.path.dirname(os.path.abspath(__file__))
path = os.path.join(here, "..", "extensions", "pi-subagents", "tooldefs.json")
tools = json.load(open(path))
want = ["subagent", "subagent_agents", "subagent_status", "subagent_steer", "subagent_resume", "subagent_stop", "subagent_wait", "subagent_reply"]
missing = [n for n in want if n not in tools]
stale = [n for n in ("subagents_enable", "bg_wait", "subagent_supervisor") if n in tools]
if missing or stale or sorted(tools) != sorted(want):
    sys.exit(f"tooldefs.json is not the v0.91.0 core set: missing={missing} stale={stale} have={sorted(tools)}")
for name in want:
    entry = tools[name]
    if not entry.get("description") or not isinstance(entry.get("parameters"), dict):
        sys.exit(f"{name}: needs a description and parameters schema")
print("tooldefs.json matches the v0.91.0 core tool set")
