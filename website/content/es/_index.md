---
title: "Remembrances"
linkTitle: "Remembrances"
description: "Memoria para agentes IA que se queda en tu máquina. Un servidor MCP open source con seis tipos de memoria a largo plazo."
# La portada la genera layouts/home.html a partir de estos datos.
hero:
  badge: "v3.1.0 · SurrealDB 4"
  title: ["Memoria para agentes IA", "que se queda en", "tu máquina"]
  lead: "Un servidor MCP que da a Claude, Cursor y a cualquier cliente MCP seis tipos de memoria a largo plazo: hechos, notas semánticas, un grafo de conocimiento, eventos, tus documentos Markdown y tu código."
  install: "Instalar en una línea"
  github: "Ver en GitHub"
  meta: "Open source · Embeddings locales · Linux, macOS y Docker"
  image_alt: "Un campo de ceros y unos. Una ruta de recuerdo ilumina en secuencia ocho memorias relacionadas."
layers:
  eyebrow: "Seis capas de memoria"
  title: ["Elige la memoria adecuada", "para cada pregunta"]
  group_label: "Capas de memoria"
  items:
    - id: facts
      name: "Facts"
      kicker: "Clave-valor"
      title: "Respuestas exactas, al instante"
      text: "Guarda lo que un agente nunca debe equivocar: una región de despliegue, el plan de un cliente, una regla de nombres. Una clave, un valor, sobrescrito en el sitio y con el valor anterior guardado como historial."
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
      kicker: "Semántica"
      title: "Recuerda por significado, no por palabras clave"
      text: "Notas y decisiones se convierten en embeddings generados en tu máquina. Pregunta en lenguaje natural y vuelven las memorias más cercanas, ordenadas por similitud."
      code: |-
        search_vectors(
          query: "¿cómo rotamos las claves de API?",
          limit: 5
        )
        → 0.83  Las claves rotan cada 90 días con vault…
        → 0.71  Las claves de staging están en .env.staging…
      tools: "add_vector · search_vectors · update_vector · delete_vector"
    - id: graph
      name: "Graph"
      kicker: "Entidades"
      title: "Quién sabe qué, y cómo se conecta"
      text: "Personas, servicios y proyectos como entidades con relaciones tipadas. Recorre hasta cinco saltos para responder preguntas que ninguna nota contiene por sí sola."
      code: |-
        create_relationship(
          from: "billing-api",
          to: "postgres-main",
          type: "depends_on"
        )

        traverse_graph(start: "billing-api", depth: 2)
      tools: "create_entity · create_relationship · traverse_graph · get_entity"
    - id: events
      name: "Eventos"
      kicker: "Línea temporal"
      title: "Qué pasó, y cuándo"
      text: "Un diario con fecha y hora de incidentes, versiones y conversaciones. Busca por significado y por ventana de tiempo a la vez: últimos 7 días, un rango de fechas o ambos."
      code: |-
        search_events(
          query: "fallos de pago",
          last_days: 7
        )
        → 2026-11-24 09:12  incident  Timeout del webhook de Stripe…
      tools: "save_event · search_events"
    - id: kb
      name: "Base de conocimiento"
      kicker: "Markdown"
      title: "Tu carpeta de documentos, con búsqueda"
      text: "Apunta a una carpeta de Markdown. Los ficheros se trocean, se convierten en embeddings y un watcher los mantiene sincronizados. Etiquetas, wiki links y fechas del front matter se convierten en filtros."
      code: |-
        kb_search_documents(
          query: "relevo de guardia",
          tags: ["runbook"],
          sort: "updated"
        )
        → runbooks/on-call.md  updated 2026-11-21
      tools: "kb_add_document · kb_search_documents · kb_related_documents · kb_mark_outdated"
    - id: code
      name: "Código"
      kicker: "Tree sitter"
      title: "Busca en el código como piensas"
      text: "Indexa proyectos en más de 14 lenguajes. Encuentra símbolos por nombre o por intención, lee su contexto y edita una función por símbolo en lugar de por número de línea."
      code: |-
        code_hybrid_search(
          project: "billing",
          query: "¿dónde reintentamos los cobros fallidos?"
        )
        → internal/charge/retry.go  RetryCharge()
      tools: "code_index_project · code_hybrid_search · code_find_symbol · code_replace_symbol"
how:
  eyebrow: "Cómo funciona"
  title: ["Tres pasos, y tu", "agente recuerda"]
  image_alt: "Diagrama: un agente habla con el servidor MCP de Remembrances, que dirige cada petición a uno de cinco almacenes de memoria."
  steps:
    - title: "Instala el servidor"
      text: "Un script o una imagen Docker. Descarga un modelo de embeddings de 768 dimensiones que funciona en CPU."
    - title: "Añádelo a tu cliente"
      text: "Regístralo como servidor MCP. Aparecen más de 50 herramientas, cada una con su propia página de ayuda que el agente puede leer."
    - title: "Trabaja como siempre"
      text: "El agente guarda lo que aprende y lo recuerda en la siguiente sesión, la semana que viene o en la máquina de un compañero."
tagline:
  label: "Por qué Remembrances"
  text: "Tu agente lo olvida todo cuando termina la sesión. Remembrances guarda lo que importa, en tu máquina, y te lo devuelve en el momento en que hace falta."
features:
  eyebrow: "Por qué lo eligen los equipos"
  title: ["Privado, portable", "y compartido cuando quieras"]
  items:
    - title: "Privado por defecto"
      text: "Los embeddings salen de un modelo GGUF local o de tu propio Ollama. Nada sale de la máquina salvo que lo apuntes a una API."
    - title: "Un binario, base de datos embebida"
      text: "SurrealDB 4 se ejecuta dentro del proceso. O conéctalo a un SurrealDB remoto cuando todo el equipo necesite un único almacén."
    - title: "Pensado para equipos"
      text: "El modo equipo comparte una memoria entre personas y agentes, y registra quién escribió cada hecho."
install:
  eyebrow: "Inicio rápido"
  title: ["Funcionando en", "menos de un minuto"]
  text: "Gratis y open source. Sin cuenta, sin clave de API, sin base de datos en la nube."
  group_label: "Método de instalación"
  methods:
    - label: "Linux o macOS"
      cmd: "curl -fsSL https://raw.githubusercontent.com/madeindigio/remembrances-mcp/main/scripts/install.sh | bash"
      note: "Instala el binario y un modelo de embeddings local. Sin cuenta, sin clave de API."
    - label: "Docker"
      cmd: |-
        docker run -it --rm \
          -v ./data:/data \
          -v ./kb:/knowledge-base \
          ghcr.io/madeindigio/remembrances-mcp:cpu
      note: "Windows: usa esta imagen o la versión de Linux dentro de WSL."
    - label: "Claude Code"
      cmd: |-
        claude mcp add remembrances -- remembrances-mcp \
          --gguf-model-path ~/models/nomic-embed-text-v1.5.Q4_K_M.gguf \
          --db-path ~/.remembrances/db
      note: "Funciona con cualquier cliente MCP: Claude Desktop, Cursor, VS Code, Windsurf."
faq:
  eyebrow: "Preguntas frecuentes"
  title: ["Preguntas antes", "de instalar"]
  items:
    - q: "¿Envía mis datos a algún sitio?"
      a: "No. Con un modelo GGUF o un Ollama local, los embeddings y el almacenamiento se quedan en tu máquina. Un endpoint compatible con OpenAI es opcional."
    - q: "¿Con qué clientes MCP funciona?"
      a: "Con cualquier cliente que hable MCP por stdio o Streamable HTTP: Claude Code, Claude Desktop, Cursor, VS Code, Windsurf y otros."
    - q: "¿Necesito ejecutar una base de datos?"
      a: "No. La versión por defecto lleva SurrealDB 4 embebido y guarda todo en una carpeta. También admite un servidor SurrealDB 4 remoto."
    - q: "¿Puede un equipo compartir una memoria?"
      a: "Sí. El modo equipo sirve una memoria por HTTP con un token por persona, y registra qué usuario y qué agente escribió cada entrada."
    - q: "¿Cuánto cuesta?"
      a: "Remembrances es open source y gratis. Solo pagas el hardware donde se ejecuta."
    - q: "¿Cómo actualizo desde 2.x?"
      a: "La versión 3 necesita SurrealDB 4. Ejecuta remembrances-mcp migrate-v4 una vez; la guía explica primero cómo hacer copias de seguridad."
      link: "docs/surrealdb/"
cta:
  title: ["Dale a tu agente", "memoria hoy"]
  install: "Instalar en una línea"
  docs: "Leer la documentación"
---
