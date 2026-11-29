---
title: "Remembrances 3.1: what is new since 1.19"
linkTitle: "Release 3.1"
date: 2026-11-29
categories: [release]
tags: [release, update, team-mode, knowledge-base]
description: "Share one memory with your team, a smarter knowledge base, long notes remembered in full, and an easier install."
---

It has been a while since our last release post. Remembrances went from 1.19 to
**3.1** in that time, and the way your AI agent remembers things changed a lot.
Here is what you will notice, without the technical details.

## Share one memory with your team

Until now each person had their own memory. With **team mode**, your whole team
can use the same one: what one agent learns on Monday, a teammate's agent can
use on Tuesday. Everyone signs in with their own key, so you can always see who
saved what.

Team mode is optional. If you work alone, nothing changes for you.

[How to set up team mode]({{< relref "/docs/team-mode" >}})

## A knowledge base that keeps itself in order

Your Markdown notes and documents got much more useful:

- **Tags.** Label documents (for example `projects/website`) and search only
  within a tag.
- **Links between notes.** Write `[[another note]]` and the agent can follow the
  link, see which notes point to a document, and find related ones.
- **Dates.** Ask for the most recent documents first, or only those changed this
  month.
- **Out of date documents.** Mark a document as outdated or replaced by a newer
  one. Your agent stops using it by default, so it does not repeat old
  information.
- **Notes without a file.** Your agent can save a document straight into memory
  when there is no folder to write it to.
- **Whole documents.** Asking for a document now returns all of it, not just the
  first piece.

[Knowledge base guide]({{< relref "/docs/tools-kb" >}})

## Long notes are remembered in full

Before, a long note could be cut short when it was saved, so a detail near the
end was easy to miss. Now every word counts: long notes and events are split
into parts, and a search finds the note through the part that matches best. That
detail at the bottom of a three page meeting summary is found again.

## Use the model you like, safely

You can pick a different model for understanding text (local, Ollama or OpenAI).
Remembrances checks that the model matches the memory you already have. If you
switch to an incompatible one, it tells you right away and gives you a simple
command to convert your memory, instead of quietly returning poor results.

## Easier to install, nothing extra to run

The database is built in and was updated to a newer, faster version. There is
still nothing else to install or keep running: one download and you are ready.
There are also new builds for computers with an Intel graphics card or AI chip,
which make the local model faster.

## Safer by default

- If you open Remembrances to your network, it now asks for a key. It will not
  accept anonymous connections from other computers.
- Each team or organisation only sees its own memories and code projects.

## Other improvements

- Code search understands more languages, COBOL included.
- Your agent can work with people and things in its memory graph by name.
- Searches return exactly the number of results you ask for.
- A new website and documentation, easier to read on any device.

## Updating from an older version

If you start fresh, just install and go. If you already have memories from
version 1.x or 2.x, they are kept: the
[getting started guide]({{< relref "/docs/getting-started" >}}) explains the
single step that moves them to the new database.

[See all releases](https://github.com/madeindigio/remembrances-mcp/releases)
