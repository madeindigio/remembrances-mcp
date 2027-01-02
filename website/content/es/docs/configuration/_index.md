---
title: "Configuración"
linkTitle: "Configuración"
weight: 2
description: >
  Configura Remembrances según tus necesidades
---

## Métodos de Configuración

Remembrances puede configurarse usando:

1. **Archivo de configuración YAML** (recomendado)
2. **Variables de entorno**
3. **Flags de línea de comandos**

Prioridad: Flags CLI > Variables de entorno > Archivo YAML > Valores por defecto

## Configuración YAML

Crea un archivo de configuración en:
- **Linux**: `~/.config/remembrances/config.yaml`
- **macOS**: `~/Library/Application Support/remembrances/config.yaml`

O especifica una ruta personalizada con `--config`:

```yaml
# Configuración de base de datos, sólo si usas SurrealDB embebida, sino, comenta esta línea
db-path: "./remembrances.db"

# Embeddings GGUF (recomendado por portabilidad y privacidad)
gguf-model-path: "./nomic-embed-text-v1.5.Q4_K_M.gguf"
gguf-threads: 8
gguf-gpu-layers: 32

# Alternativa: Ollama, si prefieres usar Ollama para embeddings (descomenta las siguientes líneas, tendrás que comentar las anteriores de GGUF)
# ollama-url: "http://localhost:11434"
# ollama-model: "nomic-embed-text"

# Alternativa: OpenAI (si prefieres usar OpenAI embeddings API - menos privacidad, pero más fácil de usar y no necesitas hardware potente)
# openai-key: "sk-..."
# openai-model: "text-embedding-3-large"

# Opciones de transporte
# MCP Streamable HTTP es el transporte de red recomendado para las tools de MCP.
# Sin autenticación, enlaza una dirección loopback (127.0.0.1:3000) o activa team-mode:
# un listener sin autenticación en todas las interfaces se rechaza al arrancar.
mcp-http: false
mcp-http-addr: "3000"
mcp-http-endpoint: "/mcp"

# API JSON HTTP (útil para integración con otros sistemas o agentes que no soporten MCP nativamente)
http: false
http-addr: ":8080"

# Base de conocimiento, ruta a la carpeta con ficheros markdown para indexar y usar como knowledge base, también se generarán ficheros markdown cada web que se requiera a Remembrances guardar información en la knowledge base
knowledge-base: "./kb"
```

## Variables de Entorno

Todas las opciones pueden configurarse mediante variables de entorno con prefijo `GOMEM_`:

```bash
# GOMEM_DB_PATH: Ruta a la base de datos embebida de SurrealDB (por defecto: ./remembrances.db)
export GOMEM_DB_PATH="./data.db"

# GOMEM_GGUF_MODEL_PATH: Ruta al archivo de modelo GGUF para embeddings (recomendado por portabilidad y privacidad)
export GOMEM_GGUF_MODEL_PATH="./model.gguf"

# GOMEM_GGUF_THREADS: Número de hilos a utilizar para el procesamiento GGUF (0 = auto-detectar)
export GOMEM_GGUF_THREADS=8

# GOMEM_GGUF_GPU_LAYERS: Número de capas GPU a descargar para acelerar el procesamiento (0 = solo CPU)
export GOMEM_GGUF_GPU_LAYERS=32

# GOMEM_OLLAMA_URL: URL del servidor Ollama para embeddings (alternativa a GGUF)
export GOMEM_OLLAMA_URL="http://localhost:11434"

# GOMEM_OLLAMA_MODEL: Modelo de Ollama a utilizar para embeddings (ej. nomic-embed-text)
export GOMEM_OLLAMA_MODEL="nomic-embed-text"

# GOMEM_OPENAI_KEY: Clave API de OpenAI para embeddings (menos privacidad, pero más fácil de usar)
export GOMEM_OPENAI_KEY="sk-..."

# GOMEM_OPENAI_MODEL: Modelo de OpenAI para embeddings (ej. text-embedding-3-large)
export GOMEM_OPENAI_MODEL="text-embedding-3-large"

# GOMEM_MCP_HTTP: Habilitar transporte MCP Streamable HTTP (por defecto: false)
export GOMEM_MCP_HTTP=false

# GOMEM_MCP_HTTP_ADDR: Dirección del servidor MCP Streamable HTTP (por defecto: 3000, todas las interfaces)
export GOMEM_MCP_HTTP_ADDR="127.0.0.1:3000"

# GOMEM_MCP_HTTP_ENDPOINT: Path del endpoint MCP Streamable HTTP (por defecto: /mcp)
export GOMEM_MCP_HTTP_ENDPOINT="/mcp"

# GOMEM_HTTP: Habilitar API JSON HTTP para integración con otros sistemas (por defecto: false)
export GOMEM_HTTP=false

# GOMEM_HTTP_ADDR: Dirección del servidor HTTP (por defecto: :8080, todas las interfaces)
export GOMEM_HTTP_ADDR="127.0.0.1:8080"

# GOMEM_KNOWLEDGE_BASE: Ruta a la carpeta con archivos markdown para la base de conocimiento
export GOMEM_KNOWLEDGE_BASE="./kb"

# GOMEM_SURREALDB_URL: URL para instancia remota de SurrealDB (si no se usa embebida)
export GOMEM_SURREALDB_URL=""

# GOMEM_SURREALDB_USER: Usuario para SurrealDB remoto (por defecto: root)
export GOMEM_SURREALDB_USER="root"

# GOMEM_SURREALDB_PASS: Contraseña para SurrealDB remoto (por defecto: root)
export GOMEM_SURREALDB_PASS="root"

# GOMEM_TEAM_MODE: Activa el modo equipo, una memoria compartida para todo poseedor de un token de equipo (por defecto: false)
export GOMEM_TEAM_MODE=false

# GOMEM_INSECURE_NO_AUTH: Permite servir sin autenticación en una dirección no loopback (por defecto: false)
export GOMEM_INSECURE_NO_AUTH=false

# GOMEM_TRUSTED_PROXIES: Direcciones de proxies inversos cuyo X-Forwarded-For se cree (por defecto: vacío)
export GOMEM_TRUSTED_PROXIES="172.30.42.10/32"
```

## Opciones de Configuración Clave

### Base de Datos (embebida o remota, necesitarás de un servidor SurrealDB si usas modo remoto)

Remembrances funciona con SurrealDB 4.x: el motor embebido es SurrealDB 4.0.1
(almacenamiento SurrealKV) y un servidor remoto debe ser 4.x. Los datastores
escritos por SurrealDB 3.x (v2.5.x y anteriores) hay que moverlos antes con
`remembrances-mcp migrate-v4`; ver [SurrealDB 4](../surrealdb/).

- `db-path`: Ruta a SurrealDB embebida (por defecto: `./remembrances.db`). Una ruta simple, `surrealkv://` y `file://` abren SurrealKV
- `surrealdb-namespace` / `surrealdb-database`: Namespace y base de datos (por defecto: `test` / `test`)

Y para acceder a una instancia remota de SurrealDB 4.x (si se define, se usa en lugar de `db-path`):
- `surrealdb-url`: URL para instancia remota de SurrealDB (p. ej. `ws://localhost:8000`)
- `surrealdb-user`: Usuario (por defecto: `root`)
- `surrealdb-pass`: Contraseña (por defecto: `root`)
- `surrealdb-start-cmd`: Comando para arrancar un servidor SurrealDB si falla la primera conexión (por defecto: vacío)

### Embeddings GGUF

- `gguf-model-path`: Ruta al archivo de modelo GGUF
- `gguf-threads`: Número de hilos (0 = auto-detectar)
- `gguf-gpu-layers`: Capas GPU a descargar (0 = solo CPU)

### Dimensión de los embeddings

El ancho de los vectores del esquema es el que produce el modelo de
embeddings. Al arrancar, el servidor lo mide con un único embedding de prueba
y crea un almacén nuevo con ese ancho; un almacén creado con otro ancho se
rechaza (`embedding-dimension-mismatch`) en lugar de rellenar o recortar los
vectores.

- `embedding-dimension` (`GOMEM_EMBEDDING_DIMENSION`): fija el ancho en lugar
  de medirlo (por defecto `0`, medir). Úsalo si el embedder puede no estar
  disponible al arrancar; debe coincidir con lo que produce el modelo. Sin
  él, si la prueba falla se usa el ancho con el que se creó el almacén.
- Un modelo específico para código debe producir el mismo ancho que el modelo
  principal: el almacén tiene un único ancho y se rechazan anchos distintos.

Para cambiar a un modelo de otro ancho, para el servidor, haz una copia
(`surreal export`) y vuelve a generar los embeddings con el modelo nuevo
configurado:

```bash
remembrances-mcp reembed --dry-run   # recuento por tabla, no escribe nada
remembrances-mcp reembed             # pide confirmación (--yes para omitirla)
```

`reembed` lee la misma configuración que el servidor. Regenera los
embeddings de memorias, eventos y fragmentos de la base de conocimiento a
partir del texto guardado y reconstruye los índices vectoriales con el nuevo
ancho. Los embeddings de código se borran y los ficheros indexados se marcan
como cambiados: ejecuta `code_index_project` en cada proyecto después. Una
ejecución interrumpida se puede reanudar; hasta que termine el servidor no
arranca (`reembed-incomplete`).

### Búsqueda vectorial

Una búsqueda compara todas las memorias que puede leer quien pregunta cuando
son pocas, y usa el índice vectorial cuando son muchas. Compararlas todas
nunca deja fuera ninguna; el índice es más rápido cuando se lee una parte
grande de un almacén grande.

- `exact-search-max-rows` (`GOMEM_EXACT_SEARCH_MAX_ROWS`): cuántas filas
  legibles se siguen comparando una a una (por defecto `10000`). Con `0` se usa
  siempre el índice.

Los almacenes nuevos construyen los índices vectoriales con parámetros que
encuentran más memorias de las que se parecen a pocas, por ejemplo las que
están en un idioma distinto del resto. Un almacén creado con la versión 3.1.1
o anterior conserva sus índices, que siguen funcionando pero se dejan más: en una
prueba con 100.000 memorias y el modelo bge-m3 encontraban el 92 % de las más
cercanas en un idioma minoritario, y los nuevos el 98 %. Para construirlos de
nuevo, detén el servidor y ejecuta:

```bash
remembrances-mcp rebuild-indexes --dry-run   # cuántos y cuánta memoria, sin escribir nada
remembrances-mcp rebuild-indexes
```

Lee la misma configuración que el servidor, no cambia ninguna memoria, y se
puede interrumpir y repetir. Como referencia: con 100.000 memorias de 1.024
dimensiones tardó unos dos minutos y usó 2,4 GB más de memoria; con 20.000,
cinco segundos y 300 MB. Un almacén en disco puede usar el doble de memoria. El comando dice antes cuánta necesita.

### Transporte

- `mcp-http`: Habilitar transporte MCP Streamable HTTP
- `mcp-http-addr`: Dirección del servidor MCP Streamable HTTP (por defecto: `3000`, es decir, todas las interfaces)
- `mcp-http-endpoint`: Path del endpoint MCP (por defecto: `/mcp`)
- `http`: Habilitar la API JSON HTTP (por defecto: `false`)
- `http-addr`: Dirección de la API JSON HTTP (por defecto: `:8080`, es decir, todas las interfaces)

{{% alert title="Se rechazan los listeners de red sin autenticación" color="warning" %}}
Un `mcp-http-addr` o `http-addr` que escucha en todas las interfaces o en una
dirección pública (`3000`, `:3000` y el `:8080` por defecto incluidos) es un
error de arranque si no hay ningún proveedor de autenticación cargado. Enlaza
una dirección loopback (`127.0.0.1:3000`), activa `team-mode`, carga un módulo
proveedor de autenticación o define `insecure-no-auth` para asumir el riesgo.
El modo stdio no se ve afectado.
{{% /alert %}}

### Modo equipo y control de acceso

Ver [Modo equipo](../team-mode/) para la guía completa.

| Opción | Variable de entorno | Por defecto | Significado |
|---|---|---|---|
| `team-mode` | `GOMEM_TEAM_MODE` | `false` | Una memoria compartida para todo poseedor de un token de equipo; necesita `mcp-http` o `http` |
| `insecure-no-auth` | `GOMEM_INSECURE_NO_AUTH` | `false` | Permite servir sin autenticación en una dirección no loopback |
| `admin-socket` | `GOMEM_ADMIN_SOCKET` | `admin.sock` junto al datastore | Socket unix que usa la CLI de equipo para hablar con el servidor en marcha |
| `team-invites` | `GOMEM_TEAM_INVITES` | `members` | Quién puede crear invitaciones: `members` (cualquier token de equipo) o `admin-cli` (solo la CLI) |
| `team-redeem-rate` | `GOMEM_TEAM_REDEEM_RATE` | `5` | Intentos de `POST /team/redeem` por IP de cliente y minuto |
| `trusted-proxies` | `GOMEM_TRUSTED_PROXIES` | vacío | Direcciones o CIDRs de proxies inversos cuyo `X-Forwarded-For` se cree (separados por comas en la env); lista solo las direcciones propias del proxy |
| `require-principal` | `GOMEM_REQUIRE_PRINCIPAL` | `false` | Rechaza llamadas de almacenamiento sin principal en vez de recurrir a la identidad legacy (también rechaza al usuario local de stdio) |
| `code-tools-roots` | `GOMEM_CODE_TOOLS_ROOTS` | vacío | Directorios absolutos, separados por comas, bajo los que pueden estar los proyectos de código de un tenant; vacío desactiva para los tenants las tools de indexación, vigilancia y edición de código |

```yaml
# Memoria de equipo compartida detrás de un proxy TLS
team-mode: true
mcp-http: true
mcp-http-addr: ":3000"
http: true
http-addr: ":8080"
trusted-proxies: ["172.30.42.10/32"]
```

## Configuraciones de Ejemplo

### GGUF Local con GPU

```yaml
gguf-model-path: "./nomic-embed-text-v1.5.Q4_K_M.gguf"
gguf-threads: 8
gguf-gpu-layers: 32
db-path: "./remembrances.db"
```

### Integración con Ollama

```yaml
ollama-url: "http://localhost:11434"
ollama-model: "nomic-embed-text"
db-path: "./remembrances.db"
```

### Modo API HTTP

```yaml
http: true
http-addr: "127.0.0.1:8080"   # o ":8080" con team-mode: true
```

### Modelos de Embedding Específicos para Código

Para resultados óptimos en búsqueda de código al usar la función de [Indexación de Código](/es/docs/code-indexing/), puedes configurar un modelo de embedding dedicado especializado en código:

```yaml
# Usa las mismas opciones de proveedor que el embedder principal
# GGUF (recomendado para despliegues locales y enfocados en privacidad)
code-gguf-model-path: "./coderankembed.Q4_K_M.gguf"

# O Ollama
# code-ollama-model: "jina/jina-embeddings-v3"

# O OpenAI
# code-openai-model: "text-embedding-3-large"
```

**Modelos de Embedding de Código Recomendados:**

| Proveedor | Modelo | Notas |
|-----------|--------|-------|
| GGUF | CodeRankEmbed (Q4_K_M) | Mejor para búsqueda de código local y privada |
| Ollama | jina-embeddings-v3 | Buen equilibrio entre calidad y velocidad |
| OpenAI | text-embedding-3-large | Alta calidad, basado en nube |

**Comportamiento de Fallback:** Si no se configura un modelo específico para código, Remembrances usa automáticamente tu modelo de embedding por defecto para la indexación de código.

**Variables de Entorno:**
```bash
export GOMEM_CODE_GGUF_MODEL_PATH="./coderankembed.Q4_K_M.gguf"
export GOMEM_CODE_OLLAMA_MODEL="jina/jina-embeddings-v3"
export GOMEM_CODE_OPENAI_MODEL="text-embedding-3-large"
```

### Configuración a través de parámetros CLI

Dispones de toda la configuración anterior a través de flags en la línea de comandos. Revisa la ayuda con:

```bash
remembrances-mcp --help
```
