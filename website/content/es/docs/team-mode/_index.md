---
title: "Modo equipo: una memoria compartida online"
linkTitle: "Modo equipo"
weight: 4
description: >
  Usa un servidor Remembrances como memoria compartida de un equipo, con tokens de equipo, invitaciones y TLS
---

El modo equipo convierte un servidor Remembrances en la memoria compartida de
un equipo. Todo el que tenga un **token de equipo** válido lee y escribe la
misma memoria: los facts, vectores, base de conocimiento, grafo, eventos e
índice de código que guarda un miembro, los encuentran todos los demás.

No hay roles, ACLs ni permisos por usuario. El modo equipo es a propósito la
configuración multiusuario útil más simple; ver
[Modo equipo frente a AlchemAI Mem](#modo-equipo-frente-a-alchemai-mem).

## Conceptos

| Término | Qué es |
|---|---|
| Equipo | Uno por datastore. Se crea una vez con `remembrances-mcp team init`. |
| Token de equipo | `rmt_<id>_<secreto>`. Los clientes MCP lo envían como `Authorization: Bearer rmt_...`. Acceso total de lectura y escritura a la memoria del equipo. |
| Código de invitación | `rmi_<id>_<secreto>`. Se canjea por un token nuevo en `POST /team/redeem`. Tiene número de usos y caducidad. |
| Socket de administración | `admin.sock` en el directorio del datastore. La CLI de equipo habla por él con el servidor en marcha. |
| Operador | Quien ejecuta el proceso del servidor y su CLI. Solo el operador emite, lista y revoca tokens. |

La parte id de un token o invitación es pública (sale en `token list`, en los
logs y en `created_by`). El secreto son 256 bits aleatorios; el servidor guarda
solo su digest SHA-256, así que un token perdido no se puede recuperar, solo
revocar y volver a emitir.

Todos los tokens actúan como el mismo principal (la org y el scope del equipo).
Cada token tiene su propio registro de usuario, usado solo para atribuir filas
(`created_by`), nunca para filtrarlas.

## Desplegar una memoria compartida online

El modo equipo necesita al menos un transporte de red, MCP Streamable HTTP
(`--mcp-http`) y/o la API HTTP (`--http`):

```yaml
# config.yaml
team-mode: true          # GOMEM_TEAM_MODE=true
mcp-http: true
mcp-http-addr: ":3000"   # aquí conectan los clientes MCP (/mcp)
http: true
http-addr: ":8080"       # API HTTP: /health, /team/invites, /team/redeem
```

Hasta que existe un equipo, MCP y la API HTTP responden `503 Service Unavailable`
con un mensaje que remite a `remembrances-mcp team init`. Solo `GET /health`
responde `200`, en ambos listeners, para que los orquestadores vean un proceso vivo.

El modo equipo se niega a arrancar junto a otro proveedor de autenticación (por
ejemplo el módulo AlchemAI Mem): dos fuentes de identidad discreparían sobre
quién es el llamante.

**Pon siempre TLS delante.** Un bearer token sobre HTTP plano en una red lo
puede leer cualquiera en el camino. El modo equipo no termina TLS por sí mismo.

### Docker con Caddy (recomendado)

Las imágenes Docker vienen en modo equipo por defecto, con MCP en el puerto
3000 y la API HTTP en el 8080. El repositorio incluye `docker/compose.team.yml`,
que pone Caddy delante con HTTPS automático. Ningún puerto de Remembrances se
publica; solo Caddy llega a ellos.

```bash
TEAM_DOMAIN=memory.example.com docker compose -f docker/compose.team.yml up -d
docker compose -f docker/compose.team.yml exec remembrances \
  remembrances-mcp team init --name "Acme"
```

La parte relevante del fichero compose:

```yaml
services:
  remembrances:
    image: ghcr.io/madeindigio/remembrances-mcp:cpu
    expose: ["3000", "8080"]
    environment:
      # Confía solo en la dirección de Caddy, no en la subred (ver Proxies de confianza).
      GOMEM_TRUSTED_PROXIES: "172.30.42.10/32"
    networks: [team]
    volumes:
      - remembrances-data:/data
      - remembrances-kb:/knowledge-base
  caddy:
    image: caddy:2
    ports: ["80:80", "443:443", "443:443/udp"]
    environment:
      TEAM_DOMAIN: ${TEAM_DOMAIN:?set TEAM_DOMAIN to the public host name}
    networks:
      team:
        ipv4_address: 172.30.42.10
    volumes:
      - ./Caddyfile.team:/etc/caddy/Caddyfile:ro
networks:
  team:
    ipam:
      config:
        - subnet: 172.30.42.0/24
```

Y `docker/Caddyfile.team`, que manda `/team/*` y `/health` a la API HTTP y todo
lo demás (`/mcp`) al listener MCP:

```caddyfile
{$TEAM_DOMAIN} {
	encode zstd gzip

	handle /team/* {
		reverse_proxy remembrances:8080
	}
	handle /health {
		reverse_proxy remembrances:8080
	}
	handle {
		# MCP Streamable HTTP envía server-sent events: sin buffer.
		reverse_proxy remembrances:3000 {
			flush_interval -1
		}
	}
}
```

Con un solo contenedor en vez de compose, publica los puertos solo en loopback
y pon tu propio proxy TLS delante:

```bash
docker run -d --name remembrances-mcp \
  -p 127.0.0.1:3000:3000 -p 127.0.0.1:8080:8080 \
  -v /ruta/a/data:/data -v /ruta/a/kb:/knowledge-base \
  ghcr.io/madeindigio/remembrances-mcp:cpu
docker exec remembrances-mcp remembrances-mcp team init --name "Acme"
```

`docker exec` se ejecuta como el usuario del contenedor, que es lo que exige el
socket de administración (`/data/admin.sock`).

Para ejecutar una imagen Docker **sin** autenticación, algo seguro solo en una
máquina privada, define `GOMEM_TEAM_MODE=false` y `GOMEM_INSECURE_NO_AUTH=true`.

### Binario directo

```bash
remembrances-mcp --team-mode \
  --mcp-http --mcp-http-addr :3000 \
  --http --http-addr :8080 \
  --db-path surrealkv:///srv/remembrances/remembrances.db
```

Después, con el mismo usuario del sistema, en otra shell:

```bash
remembrances-mcp team init --name "Acme" --db-path surrealkv:///srv/remembrances/remembrances.db
```

Pon delante un proxy inverso con TLS (Caddy, nginx, un balanceador) que envíe
`/mcp` al puerto 3000 y `/team/*` y `/health` al 8080, como en el Caddyfile de
arriba. Si el proxy está en la misma máquina, puedes enlazar `127.0.0.1:3000` y
`127.0.0.1:8080` para que nada más llegue a los puertos.

## Arranque: `team init`

```bash
remembrances-mcp team init --name "Acme"
```

Crea el equipo e imprime su primer token, con etiqueta `admin`, en **stdout,
una sola vez**. Todo lo demás va a stderr, así que el token se puede capturar:

```bash
TOKEN=$(remembrances-mcp team init --name "Acme")
```

En instalaciones desatendidas, escríbelo en un fichero. Se crea con modo 0600 y
nunca se sobrescribe un fichero existente:

```bash
remembrances-mcp team init --name "Acme" --token-file /run/secrets/rm-admin-token
# o
REMEMBRANCES_TEAM_TOKEN_FILE=/run/secrets/rm-admin-token remembrances-mcp team init --name "Acme"
```

## Tokens

Emite un token por persona o máquina, para poder revocarlos uno a uno:

```bash
remembrances-mcp team token issue --label "alice portátil"
remembrances-mcp team token issue --label "ci runner" --expires 30d
remembrances-mcp team token issue --label "bob" --expires 2026-12-31T00:00:00Z --token-file ./bob.token
remembrances-mcp team token list            # añade --json para scripts
remembrances-mcp team token revoke <id>
```

`--expires` acepta una duración (`72h`, `30d`) o una fecha RFC 3339; por
defecto no caduca. `last_used_at` se actualiza como mucho una vez por minuto y token.

**La revocación** surte efecto en la siguiente petición (no hay caché de
tokens). Revoca además todas las invitaciones que creó ese token, los tokens
canjeados con ellas y, a su vez, sus invitaciones, de modo que un miembro a
punto de irse no puede crear una invitación y volver con un token nuevo. Las
personas invitadas por un miembro revocado pierden el acceso con él; emíteles
tokens nuevos. Un token perdido se revoca, no se rota.

Gestionar tokens (emitir, listar, revocar) es solo de la CLI; un token de
equipo no puede hacerlo.

## Invitaciones

Un código de invitación permite a alguien nuevo obtener un token sin que el
operador se lo entregue. Tiene un número de usos (por defecto 1) y una
caducidad (por defecto 7 días).

### Invitaciones del operador (CLI)

```bash
remembrances-mcp team invite create --max-uses 5 --expires 14d
remembrances-mcp team invite create --expires never
remembrances-mcp team invite list
remembrances-mcp team invite revoke <id>
```

Las invitaciones del operador desde la CLI no tienen límite.

### Invitaciones de miembros (tools MCP y HTTP)

Cualquier miembro puede crear invitaciones con su propio token, salvo que el
operador haya puesto `team-invites: admin-cli`. Las invitaciones de miembros
caducan por defecto a los 7 días, como mucho 30 días después, y admiten como
máximo 1000 usos.

Tools MCP, registradas solo en modo equipo:

| Tool | Argumentos |
|---|---|
| `team_create_invite` | `max_uses` (por defecto 1), `expires_in_hours` (por defecto 168) |
| `team_list_invites` | ninguno; muestra id, usos, creador, caducidad y estado (nunca los códigos) |
| `team_revoke_invite` | `id` |

API HTTP, `POST /team/invites` (ambos campos opcionales):

```bash
curl -X POST https://memory.example.com/team/invites \
  -H "Authorization: Bearer rmt_..." \
  -d '{"max_uses": 1, "expires_at": "2026-12-31T00:00:00Z"}'
```

Con `team-invites: admin-cli` (`GOMEM_TEAM_INVITES=admin-cli`) las tools y
`POST /team/invites` responden 403, y solo la CLI puede crear, listar o revocar
invitaciones.

Revocar una invitación impide nuevos canjes; los tokens ya canjeados con ella
siguen siendo válidos y se revocan uno a uno.

### Canjear una invitación

La persona nueva cambia el código por un token:

```bash
curl -X POST https://memory.example.com/team/redeem \
  -d '{"code": "rmi_...", "label": "bob portátil"}'
# {"token": "rmt_...", "token_id": "..."}
```

- `POST /team/redeem` es la única ruta del modo equipo sin autenticación.
- El token se devuelve una vez, con `Cache-Control: no-store`.
- Todo código rechazado recibe el mismo `400 {"error": "invalid or unusable invite code"}`,
  tanto si no existe como si caducó, fue revocado o está agotado.
- El canje es una única transacción de base de datos, así que canjes
  concurrentes del último uso producen exactamente un token.
- Está limitado por IP de cliente (por /64 en IPv6): `team-redeem-rate`
  intentos por minuto (por defecto 5), y responde `429` con `Retry-After`.

## Conectar clientes MCP

Los miembros configuran su cliente MCP con la URL `/mcp` del servidor y su
token como bearer token.

JSON MCP genérico (`.mcp.json` de Claude Code y clientes con el mismo formato):

```json
{
  "mcpServers": {
    "remembrances": {
      "type": "http",
      "url": "https://memory.example.com/mcp",
      "headers": { "Authorization": "Bearer rmt_..." }
    }
  }
}
```

Claude Code desde la línea de comandos:

```bash
claude mcp add --transport http remembrances https://memory.example.com/mcp \
  --header "Authorization: Bearer rmt_..."
```

No guardes el token en ficheros de configuración compartidos o versionados; es
una contraseña para toda la memoria del equipo.

## El socket de administración y la CLI de equipo

La CLI encuentra el servidor igual que el servidor encuentra su datastore: con
`--config`, la ubicación estándar de configuración, las variables `GOMEM_*` y
los flags de conexión (`--db-path`, `--surrealdb-url`, ...).

1. Primero habla con el servidor en marcha por `admin.sock`, en el directorio
   del datastore. Para `db-path: surrealkv:///data/remembrances.db` es
   `/data/admin.sock`. Se cambia con `admin-socket` (`GOMEM_ADMIN_SOCKET`).
2. Si nadie responde, abre el datastore ella misma. Un datastore embebido
   admite un solo proceso a la vez, así que esta vía offline es para cuando el
   servidor está parado. `--offline` se salta el socket.

El socket tiene modo 0600 (creado con umask 0077). Una conexión cuyo uid no es
el del servidor ni root se cierra sin respuesta. Ejecuta la CLI con el usuario
del servidor (`docker exec` lo hace en las imágenes).

En **Windows** no hay socket de administración: la CLI funciona solo offline,
con el servidor parado.

Referencia completa de la CLI:

```text
remembrances-mcp team init [--name NAME] [--token-file FILE] [--adopt-legacy [--adopt-legacy-all-users]]
remembrances-mcp team token issue [--label LABEL] [--expires 30d|RFC3339] [--token-file FILE]
remembrances-mcp team token list [--json]
remembrances-mcp team token revoke ID
remembrances-mcp team invite create [--max-uses N] [--expires 7d|RFC3339|never] [--token-file FILE]
remembrances-mcp team invite list [--json]
remembrances-mcp team invite revoke ID

flags de conexión (todos los comandos):
  --config FILE  --db-path PATH  --admin-socket PATH  --surrealdb-url URL
  --surrealdb-user U  --surrealdb-pass P  --surrealdb-namespace NS  --surrealdb-database DB
  --embedding-dimension N  --offline
```

## Proxies de confianza y TLS

El límite de canjes usa la dirección del par de la conexión. `X-Forwarded-For`
es una cabecera que cualquier cliente puede enviar, así que por defecto se
ignora, y detrás de un proxy inverso todos los clientes comparten entonces el
cubo del proxy.

Para dar a cada cliente su propio cubo, lista las direcciones **propias** del
proxy en `trusted-proxies` (CIDRs o direcciones sueltas):

```bash
GOMEM_TRUSTED_PROXIES=172.30.42.10/32,fd00:42::10/128
```

```yaml
trusted-proxies: ["172.30.42.10/32"]
```

- Nombra solo las direcciones del proxy, **nunca una red Docker entera**: la
  red también contiene su gateway, como el que aparecen todos los clientes que
  llegan por docker-proxy, y confiar en él los metería a todos en un mismo cubo.
  Por eso el fichero compose confía en el `/32` de Caddy.
- La cabecera solo se lee cuando el par directo es un proxy de confianza, y
  solo de derecha a izquierda: la primera dirección que no es a su vez un
  proxy de confianza es el cliente.
- Lista solo proxies que gestiones tú, y asegúrate de que sobrescriben o
  añaden a la cabecera en lugar de dejar pasar el valor del cliente. El
  `reverse_proxy` de Caddy lo hace por defecto; no añadas `trusted_proxies` al
  Caddyfile salvo que otro proxy tuyo esté delante de Caddy.

## Adoptar una memoria existente

Un datastore usado antes del modo equipo guarda sus filas en la org legacy de
usuario único, que los miembros del equipo no ven. `--adopt-legacy` copia la
memoria legacy del usuario local (su scope personal y el scope sin asignar, lo
que lee el modo stdio) al scope del equipo:

```bash
remembrances-mcp team init --name "Acme" --adopt-legacy
```

Un despliegue HTTP que distinguía usuarios por `user_id` contiene además un
scope personal por etiqueta. Esos se dejan fuera por defecto, porque cualquier
miembro del equipo puede leer lo que se adopte; la CLI dice cuántas filas dejó
fuera. Para copiarlos también:

```bash
remembrances-mcp team init --name "Acme" --adopt-legacy --adopt-legacy-all-users
```

- Imprime cuántas filas de cada tabla va a copiar y luego las copia.
- **Copia, nunca mueve**: los originales se quedan, así que el modo stdio los sigue viendo.
- Las copias tienen ids deterministas, así que repetirlo solo copia filas nuevas.
- Se adoptan facts, vectores, documentos de la base de conocimiento, eventos y
  entidades. Las relaciones del grafo y los índices de código no: reindexa los
  proyectos en modo equipo.
- Sin `--adopt-legacy`, `team init` no toca los datos legacy.

## stdio y `require-principal`

Cuando `--http` es el único transporte de red, el transporte MCP stdio también
se ejecuta, y las llamadas stdio actúan como el principal local de usuario
único en la org legacy, no como el equipo. stdio solo es accesible para quien
arrancó el proceso; no ve la memoria del equipo y los miembros no lo ven a él.

El modo equipo no activa `--require-principal`. Toda petición de red ya lleva
un principal; `--require-principal` rechazaría además el principal local de
stdio. Actívalo aparte si no quieres uso local por stdio.

Las tools de código llamadas por miembros del equipo (cualquier llamante con
token es un tenant) solo funcionan en directorios dentro de `code-tools-roots`;
sin raíces configuradas están desactivadas para los miembros. En modo equipo
las instrucciones del servidor MCP no listan los proyectos de código
indexados; los miembros usan `code_list_projects`.

## Servidores sin autenticación rechazados

Con o sin modo equipo, servir sin ninguna autenticación en una dirección que
no sea loopback es ahora un **error de arranque**. Enlazar `:3000`, `3000`,
`0.0.0.0:8080` o una dirección pública sin proveedor de autenticación falla con:

```text
refusing to serve without authentication on a non-loopback address: --mcp-http-addr ":3000" listens on every interface or a public one;
enable --team-mode, bind a loopback address (for example 127.0.0.1:3000), or pass --insecure-no-auth to accept the risk
```

Soluciones, de mejor a peor: activar `--team-mode`, enlazar `127.0.0.1`, o
pasar `--insecure-no-auth` (`GOMEM_INSECURE_NO_AUTH=true`) solo en una máquina
privada. El modo stdio no se ve afectado.

## Modelo de amenazas y límites

**Un token de equipo puede** hacer todo lo que permite cualquier tool MCP o
ruta HTTP, sobre toda la memoria del equipo: leer todas las filas, escribir,
actualizar y borrar cualquier fila, indexar código y crear y revocar
invitaciones (salvo con `team-invites: admin-cli`). Trátalo como una contraseña
de la memoria compartida. No existe un token de solo lectura ni de "solo mis filas".

**Un token de equipo no puede** llegar a filas fuera del scope del equipo (la
org legacy de usuario único u otra org), gestionar tokens ni tocar el socket
de administración.

**Los secretos** nunca aparecen en el log del servidor: los logs llevan solo
ids de tokens e invitaciones. La CLI imprime un secreto solo en su propio
stdout o en un fichero 0600.

**La seguridad del transporte** es cosa de tu proxy: termina TLS delante del
servidor.

Límites:

- Un equipo por datastore.
- Sin permisos por miembro.
- Windows: sin socket de administración; la CLI funciona solo offline.
- `--adopt-legacy` no adopta relaciones del grafo ni índices de código.

## Modo equipo frente a AlchemAI Mem

El modo equipo es la opción open source de todo o nada: **todo el que tiene un
token ve y cambia todo**. Si necesitas algo de lo siguiente, eso es el módulo
comercial **AlchemAI Mem**, no el modo equipo:

- roles, ACLs o permisos por usuario;
- scopes privados y de grupo, concesiones, acceso de solo lectura o de "solo mis filas";
- SSO / un proveedor de identidad externo.

No pueden funcionar juntos: el modo equipo se niega a arrancar si hay cargado
otro proveedor de autenticación como AlchemAI Mem.

## Claves de configuración

| Clave | Env | Por defecto | Significado |
|---|---|---|---|
| `team-mode` | `GOMEM_TEAM_MODE` | `false` | Activa el modo equipo (necesita `mcp-http` o `http`) |
| `insecure-no-auth` | `GOMEM_INSECURE_NO_AUTH` | `false` | Permite servir sin autenticación en una dirección no loopback |
| `admin-socket` | `GOMEM_ADMIN_SOCKET` | `admin.sock` junto al datastore | Ruta del socket de administración |
| `team-invites` | `GOMEM_TEAM_INVITES` | `members` | Quién puede crear invitaciones: `members` o `admin-cli` |
| `team-redeem-rate` | `GOMEM_TEAM_REDEEM_RATE` | `5` | Canjes por IP de cliente y minuto |
| `trusted-proxies` | `GOMEM_TRUSTED_PROXIES` | vacío | Direcciones/CIDRs de proxies cuyo `X-Forwarded-For` se cree (separados por comas en la env) |

Las tablas del modo equipo las crea la migración de esquema v15. Ver también
[Configuración](../configuration/) y [SurrealDB 4](../surrealdb/).
