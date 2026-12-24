---
title: Let Claude run it for you
short: Claude and assistants
description: Connect Claude or another assistant that speaks MCP to your panel, with a key that may only look, work, or have full control.
---
Give Claude, or another assistant that speaks the Model Context Protocol (MCP), a key of its own. Then say what you want, for example: "Which apps run on my Gocker?"

## Connect Claude Code

1. Open **Settings → Connect Claude** in the panel.
2. Choose what the assistant may do, and for which apps.
3. Press **Create key**. The panel shows a finished command. Paste it into a terminal and start `claude`.

The key is shown only once. Make one key per computer, so you can take back a single one.

## What it may do

| | |
|---|---|
| **Only look** | Lists, logs and numbers. It changes nothing. |
| **Work** | Publishes, restarts, sets variables and domains. What asks for your password stays closed. |
| **Full control** | Everything you may do yourself |

Start with **Only look**. A key can also end by itself after 30 days, 90 days or a year.

## Other assistants

For Cursor, VS Code and others, the same page shows the lines for their MCP settings.

Is your panel only reachable from your own computer? Then the command line can pass the questions on. [Sign in](command-line.md) first, then add it:

```sh
claude mcp add gocker -- gocker mcp
```

> An assistant can make mistakes. Give it only the apps it needs, and look at **People and roles → Activity** to see what was done.
