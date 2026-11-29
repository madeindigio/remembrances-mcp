---
title: "Remembrances"
linkTitle: "Remembrances"
description: "Memory for AI agents that stays on your machine. An open source MCP server with six kinds of long term memory."
# The home page is rendered by layouts/home.html from the data below.
hero:
  badge: "v3.1.0 · SurrealDB 4"
  title: ["Memory for AI agents", "that stays on", "your machine"]
  lead: "An MCP server that gives Claude, Cursor and any MCP client six kinds of long term memory: facts, semantic notes, a knowledge graph, events, your Markdown docs and your code."
  install: "Install in one line"
  github: "View on GitHub"
  meta: "Open source · Local embeddings · Linux, macOS and Docker"
  image_alt: "A field of zeros and ones. A recall path lights up eight related memories in sequence."
layers:
  eyebrow: "Six memory layers"
  title: ["Pick the right memory", "for each question"]
  group_label: "Memory layers"
  items:
    - id: facts
      name: "Facts"
      kicker: "Key value"
      title: "Exact answers, instantly"
      text: "Store the things an agent must never get wrong: a deploy region, a customer tier, a naming rule. One key, one value, overwritten in place with the old value kept as history."
      code: |-
        save_fact(
          key: "deploy.region",
          value: "eu-west-3"
        )

        get_fact(key: "deploy.region")
        → eu-west-3
      tools: "save_fact · get_fact · list_facts · delete_fact"
    - id: vectors
      name: "Vectors"
      kicker: "Semantic"
      title: "Recall by meaning, not keywords"
      text: "Notes and decisions become embeddings generated on your machine. Ask in plain language and the closest memories come back ranked by similarity."
      code: |-
        search_vectors(
          query: "how do we rotate API keys?",
          limit: 5
        )
        → 0.83  Keys rotate every 90 days via vault…
        → 0.71  Staging keys live in .env.staging…
      tools: "add_vector · search_vectors · update_vector · delete_vector"
    - id: graph
      name: "Graph"
      kicker: "Entities"
      title: "Who knows what, and how it connects"
      text: "People, services and projects as entities with typed relationships. Traverse up to five hops to answer questions that no single note contains."
      code: |-
        create_relationship(
          from: "billing-api",
          to: "postgres-main",
          type: "depends_on"
        )

        traverse_graph(start: "billing-api", depth: 2)
      tools: "create_entity · create_relationship · traverse_graph · get_entity"
    - id: events
      name: "Events"
      kicker: "Timeline"
      title: "What happened, and when"
      text: "A timestamped journal of incidents, releases and conversations. Search by meaning and by time window together: last 7 days, a date range, or both."
      code: |-
        search_events(
          query: "payment failures",
          last_days: 7
        )
        → 2026-11-24 09:12  incident  Stripe webhook timeout…
      tools: "save_event · search_events"
    - id: kb
      name: "Knowledge base"
      kicker: "Markdown"
      title: "Your docs folder, searchable"
      text: "Point it at a folder of Markdown. Files are chunked, embedded and kept in sync by a watcher. Tags, wiki links and front matter dates become filters."
      code: |-
        kb_search_documents(
          query: "on call handover",
          tags: ["runbook"],
          sort: "updated"
        )
        → runbooks/on-call.md  updated 2026-11-21
      tools: "kb_add_document · kb_search_documents · kb_related_documents · kb_mark_outdated"
    - id: code
      name: "Code"
      kicker: "Tree sitter"
      title: "Search a codebase like you think"
      text: "Index projects in 14+ languages. Find symbols by name or by intent, read their context, and edit a function by symbol instead of by line number."
      code: |-
        code_hybrid_search(
          project: "billing",
          query: "where do we retry failed charges?"
        )
        → internal/charge/retry.go  RetryCharge()
      tools: "code_index_project · code_hybrid_search · code_find_symbol · code_replace_symbol"
how:
  eyebrow: "How it works"
  title: ["Three steps, then", "your agent remembers"]
  image_alt: "Diagram: an agent talks to the Remembrances MCP server, which routes each request to one of five memory stores."
  steps:
    - title: "Install the server"
      text: "One script or one Docker image. It downloads a 768 dimension embedding model that runs on CPU."
    - title: "Add it to your client"
      text: "Register it as an MCP server. Over 50 tools appear, each with its own help page the agent can read."
    - title: "Work as usual"
      text: "The agent saves what it learns and recalls it in the next session, the next week, or on a teammate's machine."
tagline:
  label: "Why Remembrances"
  text: "Your agent forgets everything when the session ends. Remembrances keeps what matters, on your machine, and hands it back the moment it is needed."
features:
  eyebrow: "Why teams pick it"
  title: ["Private, portable", "and shared when you want"]
  items:
    - title: "Private by default"
      text: "Embeddings come from a local GGUF model or your own Ollama. Nothing leaves the machine unless you point it at an API."
    - title: "One binary, embedded database"
      text: "SurrealDB 4 runs inside the process. Or connect to a remote SurrealDB when the whole team needs one store."
    - title: "Built for teams"
      text: "Team mode shares one memory across people and agents, and records who wrote every fact."
install:
  eyebrow: "Quick start"
  title: ["Running in", "under a minute"]
  text: "Free and open source. No account, no API key, no cloud database."
  group_label: "Install method"
  methods:
    - label: "Linux or macOS"
      cmd: "curl -fsSL https://raw.githubusercontent.com/madeindigio/remembrances-mcp/main/scripts/install.sh | bash"
      note: "Installs the binary and a local embedding model. No account, no API key."
    - label: "Docker"
      cmd: |-
        docker run -it --rm \
          -v ./data:/data \
          -v ./kb:/knowledge-base \
          ghcr.io/madeindigio/remembrances-mcp:cpu
      note: "Windows: use this image or the Linux build inside WSL."
    - label: "Claude Code"
      cmd: |-
        claude mcp add remembrances -- remembrances-mcp \
          --gguf-model-path ~/models/nomic-embed-text-v1.5.Q4_K_M.gguf \
          --db-path ~/.remembrances/db
      note: "Any MCP client works: Claude Desktop, Cursor, VS Code, Windsurf."
faq:
  eyebrow: "FAQ"
  title: ["Questions before", "you install"]
  items:
    - q: "Does it send my data anywhere?"
      a: "No. With a GGUF model or a local Ollama, embeddings and storage stay on your machine. An OpenAI compatible endpoint is optional."
    - q: "Which MCP clients does it work with?"
      a: "Any client that speaks MCP over stdio or Streamable HTTP: Claude Code, Claude Desktop, Cursor, VS Code, Windsurf and others."
    - q: "Do I need to run a database?"
      a: "No. The default build embeds SurrealDB 4 and stores everything in one folder. A remote SurrealDB 4 server is supported too."
    - q: "Can a team share one memory?"
      a: "Yes. Team mode serves one memory over HTTP with a token per person, and records which user and agent wrote each entry."
    - q: "What does it cost?"
      a: "Remembrances is open source and free to run. You only pay for the hardware it runs on."
    - q: "How do I upgrade from 2.x?"
      a: "Version 3 needs SurrealDB 4. Run remembrances-mcp migrate-v4 once; the guide walks through backups first."
      link: "docs/surrealdb/"
cta:
  title: ["Give your agent", "a memory today"]
  install: "Install in one line"
  docs: "Read the docs"
---
