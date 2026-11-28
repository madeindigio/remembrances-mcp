---
title: "Herramientas de Base de Conocimiento"
linkTitle: "KB Tools"
weight: 10
description: >
  Documentos markdown con búsqueda semántica, front matter, etiquetas, enlaces wiki, fechas y obsolescencia
---

La Base de Conocimiento (KB) guarda documentos markdown y los busca por
significado. Cada documento tiene una ruta canónica, un front matter YAML
opcional, etiquetas normalizadas, `[[enlaces wiki]]` a otros documentos, una
fecha de creación y otra de actualización, y un estado que indica a los agentes
si sigue vigente.

Los documentos llegan por dos vías:

- **Ficheros** dentro del directorio de la base de conocimiento
  (`--knowledge-base`, `GOMEM_KNOWLEDGE_BASE`). Un watcher los mantiene
  sincronizados con la base de datos.
- **Herramientas**: `kb_add_document` guarda un documento y, si hay un
  directorio KB configurado, también lo escribe como fichero, salvo que pidas
  un documento virtual (solo en base de datos). Los ficheros pertenecen al
  ámbito de servicio del servidor: ver
  [Quién puede tocar los ficheros](#quién-puede-tocar-los-ficheros).

## Resumen de herramientas

| Herramienta | Qué hace |
|---|---|
| [`kb_add_document`](#kb_add_document) | Añade o sustituye un documento (respeta el front matter, etiquetas, documentos virtuales) |
| [`kb_search_documents`](#kb_search_documents) | Búsqueda semántica con filtros de etiquetas, ruta y fechas, orden por fecha y decaimiento por antigüedad |
| [`kb_get_document`](#kb_get_document) | El documento completo con sus metadatos, enlaces resueltos y backlinks |
| [`kb_list_documents`](#kb_list_documents) | Lista documentos por etiquetas, ruta y fechas, sin contenido |
| [`kb_update_document_metadata`](#kb_update_document_metadata) | Cambia etiquetas, alias, título, estado o fechas sin volver a generar embeddings |
| [`kb_mark_outdated`](#kb_mark_outdated) | Marca un documento como obsoleto, o sustituido por otro más nuevo |
| [`kb_related_documents`](#kb_related_documents) | Vecinos de un documento, o los destinos de enlace que faltan |
| [`kb_delete_document`](#kb_delete_document) | Elimina un documento (y su fichero si está respaldado por fichero) |

Todas las respuestas van en TOON, un formato de texto estructurado y compacto.
Las fechas de las respuestas son RFC 3339 en UTC. Cada herramienta tiene ayuda
detallada integrada: `how_to_use("kb")` o `how_to_use("kb_search_documents")`.

Una llamada al almacenamiento que falla se informa con el paso que ha fallado y
un código fijo, por ejemplo
`failed to search documents: storage error (code=kb_search_failed)`; el error
de la base de datos no se transmite, porque puede llevar ids de registros o de
ámbitos. El log del servidor lleva el mismo código.

## Herramientas

### kb_add_document

Incorpora un documento y genera sus embeddings. Añadir una ruta que ya existe
sustituye el documento en su sitio y conserva su fecha de creación.

| Argumento | Tipo | Por defecto | Notas |
|---|---|---|---|
| `file_path` | string | obligatorio | Ruta relativa a la raíz de la KB, por ejemplo `guides/auth.md` o `guides/auth`. Ver [Rutas](#rutas-y-el-watcher) |
| `content` | string | obligatorio | Texto markdown completo, 500 KB como máximo, que puede empezar por un [front matter](#front-matter) |
| `tags` | array de strings | etiquetas del front matter | Si se indica, sustituye a las etiquetas del front matter, también en el fichero escrito |
| `metadata` | objeto | | Metadatos del llamante guardados con el documento. `source`, `tool`, `total_size`, `chunk_size` y `chunk_overlap` los fija la herramienta |
| `virtual` | boolean | `false` | Guardar solo en base de datos, sin escribir fichero |

```json
{
  "file_path": "guides/auth.md",
  "content": "---\ntags: [security]\n---\n# Authentication\n\nTokens are described in [[tokens]].",
  "tags": ["security/auth", "guide"]
}
```

La respuesta incluye `message`, `file_path` (canónica), `origin` (`file` o
`virtual`), `status`, `tags`, `title`, `chunks`, `links` (`total`, `resolved`,
`unresolved`, y `ambiguous` cuando algún enlace coincide con varios documentos)
y `warnings` (valores del front matter descartados, YAML no válido, una ruta
guardada como virtual y el motivo).

El fichero se escribe tal como llega `content`, salvo por el argumento `tags`:
si se indica, la clave `tags` del front matter del fichero pasa a tener las
etiquetas normalizadas (o se elimina con `[]`), y el resto de claves, los
comentarios y el orden de las claves se conservan. Así el fichero y la base de
datos coinciden, y una edición posterior del fichero a mano conserva las
etiquetas.

El documento se guarda como virtual (solo en base de datos) en lugar de como
fichero cuando `virtual` es `true`, cuando no hay directorio KB configurado,
cuando la ruta termina en `.markdown` o `.mdx` (el watcher solo indexa
ficheros `.md`) y cuando quien llama está fuera del ámbito de servicio al que
pertenece el directorio KB (ver
[Quién puede tocar los ficheros](#quién-puede-tocar-los-ficheros)). Los dos
últimos casos añaden un aviso.

Solo se generan embeddings del cuerpo, no del front matter. Si el documento
tiene título, cada fragmento se embebe con el título delante, para que los
fragmentos cortos no pierdan el tema.

### kb_search_documents

Genera el embedding de la consulta y devuelve los documentos que mejor
encajan: un resultado por documento (su mejor fragmento), salvo que
`group_by_document` sea `false`. Una búsqueda agrupada ordena hasta 500
fragmentos candidatos antes de agruparlos, así que un documento largo con
muchos fragmentos coincidentes no desplaza a los demás: la respuesta trae
hasta `limit` documentos distintos.

| Argumento | Tipo | Por defecto | Notas |
|---|---|---|---|
| `query` | string | obligatorio | Consulta en lenguaje natural |
| `limit` | integer | `10` | Como máximo 100 |
| `tags` | array de strings | | Una etiqueta padre coincide con sus hijas ([Etiquetas](#etiquetas)) |
| `tags_mode` | string | `any` | `any` o `all` |
| `path_prefix` | string | | Por ejemplo `guides/`. La `/` final se respeta, así que `notes/` no coincide con `notes-old.md` |
| `since`, `until` | string | | RFC 3339 o `YYYY-MM-DD`, sobre la fecha de actualización del documento ([Fechas](#fechas-y-orden)) |
| `sort` | string | `relevance` | `relevance`, `updated` o `created` |
| `recency_half_life_days` | number | | Solo con relevancia: la puntuación se reduce a la mitad cada N días de antigüedad |
| `include_outdated` | boolean | `false` | Devuelve también los documentos obsoletos y sustituidos, marcados |
| `group_by_document` | boolean | `true` | `false` devuelve fragmentos sueltos |

```json
{
  "query": "how to rotate tokens",
  "tags": ["security"],
  "since": "2026-01-01",
  "recency_half_life_days": 90
}
```

La respuesta incluye `query`, `limit`, `sort`, `count` y `results`. Cada
resultado lleva `file_path`, `similarity` (coseno), `score` (la similitud tras
el decaimiento por antigüedad), `content` (el texto del fragmento) y, cuando se
conocen, `title`, `tags`, `status`, `outdated`, `stale`, `superseded_by`,
`doc_created_at`, `doc_updated_at` y `origin`. `chunk_index` aparece en los
resultados sin agrupar y cuando el mejor fragmento no es el primero. Los
documentos guardados antes del esquema v17 llevan `legacy: true`. Si el primer
resultado tiene vecinos, `related_to_top_result` lista hasta cinco (con la
misma puntuación que [`kb_related_documents`](#kb_related_documents)).

Sin coincidencias, la respuesta es un mensaje con `did_you_mean` y
`available_ids` (las rutas de documentos que puedes ver).

Los argumentos no válidos se rechazan con un mensaje que indica los valores
admitidos: un `sort` o `tags_mode` desconocido, una fecha mal formada, `until`
anterior a `since`, un `path_prefix` con `..`, o `recency_half_life_days` con
un orden por fecha.

### kb_get_document

Devuelve un documento completo por su ruta.

| Argumento | Tipo | Por defecto | Notas |
|---|---|---|---|
| `file_path` | string | obligatorio | `notes/x` encuentra `notes/x.md`; también encuentra documentos guardados con la clave anterior a v17, `notes/x` |

```json
{ "file_path": "guides/auth.md" }
```

La respuesta lleva `source: database`, `path` y `document` con `file_path`,
`content` (el cuerpo completo, sin front matter), `title`, `tags`, `aliases`,
`status`, `superseded_by`, `valid_until`, `review_by`, `outdated`, `stale`,
`outdated_by`, `outdated_at`, `outdated_reason`, `doc_created_at`,
`doc_updated_at`, `origin`, `front_matter` (claves desconocidas), `metadata`,
`created_by`, `updated_by` y `chunk_count`. Los campos vacíos se omiten. Junto
a él, `links` lista cada enlace wiki con su resolución y `backlinks` los
documentos que enlazan a este.

`kb_get_document` siempre devuelve el documento, sea cual sea su estado:
ocultar los obsoletos es un comportamiento por defecto de la búsqueda, no una
regla de acceso.

Alternativas: un documento guardado antes de v17 devuelve su primer fragmento
con `legacy: true` y una nota; vuelve a añadirlo o deja que el watcher lo
reindexe para obtener el documento completo. Un fichero que está en el
directorio KB pero aún no se ha indexado se devuelve tal cual con
`source: filesystem`, pero solo a quien llama desde el ámbito de servicio al
que pertenece el directorio; los demás nunca leen los ficheros.

### kb_list_documents

Un listado, no una búsqueda: sin consulta y sin contenido.

| Argumento | Tipo | Por defecto | Notas |
|---|---|---|---|
| `tags` | array de strings | | Una etiqueta padre coincide con sus hijas |
| `tags_mode` | string | `any` | `any` o `all` |
| `path_prefix` | string | | |
| `since`, `until` | string | | RFC 3339 o `YYYY-MM-DD`, sobre la fecha de actualización del documento |
| `sort` | string | `updated` | `updated` (más recientes primero), `created` (más recientes primero) o `path` |
| `include_outdated` | boolean | `false` | |
| `limit` | integer | `50` | Como máximo 500 |

```json
{ "tags": ["ops"], "since": "2026-11-01", "sort": "updated" }
```

La respuesta incluye `sort`, `limit`, `count` y `documents`, cada uno con
`file_path`, `title`, `tags`, `aliases`, `status`, `outdated`, `stale`,
`superseded_by`, las fechas, `origin`, `chunk_count` y los campos de
auditoría.

Usa `kb_list_documents` para responder «qué ha cambiado últimamente» o «todo
lo etiquetado X»; `kb_search_documents` responde «qué trata sobre X».

### kb_update_document_metadata

Cambia los metadatos de un documento sin volver a generar embeddings. Solo
cambian los campos que indiques; hace falta al menos uno.

| Argumento | Tipo | Notas |
|---|---|---|
| `file_path` | string | obligatorio |
| `tags` | array de strings | Sustituye las etiquetas; `[]` las borra |
| `aliases` | array de strings | Sustituye los alias (nombres que pueden usar los enlaces wiki) |
| `title` | string | `""` lo borra |
| `status` | string | `active`, `draft`, `outdated` o `superseded` |
| `superseded_by` | string | Ruta o slug del documento nuevo; `""` lo borra |
| `valid_until` | string | RFC 3339 o `YYYY-MM-DD`; `""` lo borra |
| `review_by` | string | RFC 3339 o `YYYY-MM-DD`; `""` lo borra |
| `reason` | string | Se registra con un cambio de estado; se rechaza si no lo hay (sin `status`, o con el estado que ya tiene el documento) |

```json
{
  "file_path": "guides/auth.md",
  "tags": ["security/auth"],
  "review_by": "2027-03-01"
}
```

En un documento con fichero también se actualiza el fichero, para que el
watcher no deshaga el cambio. Solo se fijan o eliminan las claves del front
matter de los campos que indiques; el resto de claves (incluidos los valores
que el parser no pudo leer), los comentarios, el orden de las claves y el
cuerpo quedan como estaban. La herramienta guarda el hash del contenido del
fichero nuevo junto con el cambio de metadatos, así que el evento del watcher
que sigue a la escritura encuentra el fichero sin cambios: no se regeneran
embeddings, `doc_updated_at` no se mueve y `updated_by` sigue siendo quien
llamó.

Si el fichero no se puede escribir, el cambio de metadatos se deshace y la
llamada falla, de modo que la base de datos nunca dice algo que el fichero no
dice. El fichero se deja como está, y el cambio se guarda solo en la base de
datos (`file_updated: false`, con un aviso), cuando quien llama está fuera del
ámbito de servicio al que pertenece el directorio KB (ver
[Quién puede tocar los ficheros](#quién-puede-tocar-los-ficheros)) o cuando el
fichero no se puede leer.

La respuesta incluye `message`, `document` (los metadatos, sin contenido),
`file_updated` y `warnings`.

### kb_mark_outdated

La forma corta para la obsolescencia.

| Argumento | Tipo | Notas |
|---|---|---|
| `file_path` | string | obligatorio |
| `superseded_by` | string | Ruta o slug del documento nuevo. Pone el estado `superseded` en lugar de `outdated` |
| `reason` | string | El motivo. Se rechaza si el documento ya tiene el estado resultante |

```json
{
  "file_path": "guides/deploy-v1.md",
  "superseded_by": "guides/deploy-v2.md",
  "reason": "moved to the new pipeline"
}
```

El documento sigue en la base de conocimiento: las búsquedas y listados por
defecto lo ocultan, `include_outdated: true` lo devuelve marcado y
`kb_get_document` lo devuelve siempre. Para recuperarlo, pon `status: active`
con `kb_update_document_metadata`. La respuesta tiene la misma forma que la de
`kb_update_document_metadata`.

### kb_related_documents

Explora el grafo de enlaces.

| Argumento | Tipo | Por defecto | Notas |
|---|---|---|---|
| `file_path` | string | | Omítelo para listar los documentos que faltan |
| `limit` | integer | 10 relacionados, 20 que faltan | Como máximo 100 |

```json
{ "file_path": "guides/auth.md", "limit": 5 }
```

Con `file_path`, la respuesta trae `related` (cada uno con `file_path`,
`score` y `reasons`), `links` y `backlinks`. Sin él, lista los destinos
`wanted`, cada uno con `slug`, `target` (tal como se escribió), `count`
(cuántos documentos lo enlazan) y `sources`, de más a menos enlazado. La
puntuación se explica en [Enlaces wiki](#enlaces-wiki).

### kb_delete_document

| Argumento | Tipo | Notas |
|---|---|---|
| `file_path` | string | obligatorio |

```json
{ "file_path": "docs/old-guide.md" }
```

Elimina el documento y sus fragmentos, también los guardados con la clave
anterior a v17, sin `.md`. El fichero del directorio KB se borra cuando el
documento está respaldado por fichero y quien llama está en el ámbito de
servicio al que pertenece el directorio; para cualquier otro, el fichero se
conserva, con un aviso (ver
[Quién puede tocar los ficheros](#quién-puede-tocar-los-ficheros)). Los
documentos virtuales no tienen fichero. El borrado actúa sobre un solo ámbito,
el del documento que devolvería `kb_get_document`; una copia de la misma ruta
en otro ámbito legible se queda y la alcanza una segunda llamada. La respuesta
incluye `message`, `file_path`, `database` (filas
borradas), `file_removed` y `warnings`. Una ruta desconocida responde con
sugerencias `did_you_mean`.

Si quieres que el historial siga visible pero que los agentes no lo usen,
mejor `kb_mark_outdated`.

## Front matter

Un documento puede empezar por un bloque YAML entre dos líneas `---` (la de
cierre también puede ser `...`). Se admiten una marca de orden de bytes (BOM) y
líneas en blanco antes del `---` inicial.

```markdown
---
title: Deploy guide
tags: [ops/deploy, k8s]
aliases: [Deploying]
status: active
superseded_by: guides/deploy-v2.md
valid_until: 2027-01-01
review_by: 2026-12-31
created: 2026-01-10
updated: 2026-11-28
owner: platform-team
---
# Deploy guide

Before deploying, read [[release checklist]].
```

| Clave | Valor | Significado |
|---|---|---|
| `title` | string | Título del documento. Si falta, el título es el primer `# encabezado` del cuerpo (fuera de bloques de código) |
| `tags` | lista, o string separado por comas | Ver [Etiquetas](#etiquetas) |
| `aliases` | lista, o string separado por comas | Otros nombres que pueden usar los [enlaces wiki](#enlaces-wiki) |
| `status` | `active`, `draft`, `outdated`, `superseded` | Por defecto `active`. No distingue mayúsculas |
| `superseded_by` | string | Ruta o slug del documento nuevo |
| `valid_until` | fecha | Pasada esa fecha, el documento cuenta como obsoleto |
| `review_by` | fecha | Pasada esa fecha, los resultados llevan `stale: true` (se siguen devolviendo) |
| `created`, `created_at`, `date` | fecha | Fecha de creación (la primera válida, en este orden) |
| `updated`, `updated_at` | fecha | Fecha de actualización |

Las fechas son RFC 3339 (`2026-11-28T10:00:00Z`) o `YYYY-MM-DD`, que equivale a
la medianoche UTC de ese día. Las fechas YAML sin comillas funcionan.

- **Claves desconocidas** (`owner` en el ejemplo) se conservan, en forma
  compatible con JSON, en `front_matter` y las devuelve `kb_get_document`. Los
  mapas anidados se mantienen; las fechas YAML pasan a strings RFC 3339.
- **Valores conocidos no válidos** (un estado desconocido, una fecha que no se
  puede interpretar, un título que no es un string) se descartan, y la
  respuesta de `kb_add_document` incluye un aviso por cada uno.
- **YAML no válido** nunca hace que se rechace el documento. Todo el texto,
  front matter incluido, se indexa como cuerpo, `metadata.front_matter_error`
  guarda el error del parser y `kb_add_document` avisa con
  `front matter ignored: ...`. Un bloque que es YAML válido pero no es un mapa
  (una lista, por ejemplo) cuenta como no válido.
- **Front matter con el cuerpo vacío**: se guarda como documento sin
  fragmentos. La búsqueda semántica no lo encuentra, pero sus metadatos,
  etiquetas y enlaces se listan, se enlazan y se devuelven.

## Etiquetas

Las etiquetas salen del front matter o del argumento `tags` de
`kb_add_document`, que las sustituye cuando se indica.

**Normalización**, al escribir y en cada filtro: se recortan espacios, se quitan
los `#` iniciales, se pasan a minúsculas, los espacios interiores se convierten en
`-`, se limpian los separadores `/` (sin segmentos vacíos, sin `/` al principio
ni al final, sin espacios alrededor de `/`), se descartan vacías y duplicadas y
se conserva el orden de aparición.

| Escrito | Guardado |
|---|---|
| `Security` | `security` |
| `#Release Notes` | `release-notes` |
| ` Ops / Deploy ` | `ops/deploy` |
| `a//b/` | `a/b` |

**Jerarquía.** `ops/deploy/k8s` es hija de `ops/deploy` y de `ops`: un filtro
por `ops` la encuentra. La coincidencia es por segmentos completos, nunca por
subcadenas: `op` no coincide con `ops`, y `deploy` no coincide con
`ops/deploy`.

**`tags_mode`.** `any` (por defecto) encuentra documentos con al menos una de
las etiquetas del filtro; `all` exige todas. Ambos funcionan a través de la
jerarquía: `{"tags": ["ops", "k8s"], "tags_mode": "all"}` encuentra un
documento etiquetado `ops/deploy` y `k8s`.

## Enlaces wiki

Un enlace se escribe en el cuerpo, en una sola línea:

| Sintaxis | Significado |
|---|---|
| `[[target]]` | Enlace al documento `target` |
| `[[target\|label]]` | Igual, con una etiqueta visible |
| `[[target#heading]]` | Enlace a un encabezado de `target` (se guarda, no se comprueba) |
| `[[target#heading\|label]]` | Ambas cosas |

Los enlaces dentro de bloques de código y de código en línea se ignoran. El
mismo destino y encabezado escrito dos veces cuenta una vez.

**Slugs.** Cada destino se convierte en un slug: minúsculas, sin espacios en
los extremos, sin `.md`, `.markdown` o `.mdx` final, con las secuencias de
espacios, `_` y `-` reducidas a un solo `-`, conservando `/` y sin `/` al
principio ni al final. `[[Release Checklist]]`, `[[release_checklist.md]]` y
`[[release-checklist]]` son el mismo destino.

**La resolución** se hace en el momento de la consulta, contra los documentos
que puede ver quien llama, así que un enlace escrito antes de que existiera su
destino se resuelve en cuanto se añade. Precedencia:

1. el **slug de la ruta**: `[[guides/deploy]]` coincide con `guides/deploy.md`;
2. el **slug del nombre de fichero**: `[[deploy]]` coincide con `guides/deploy.md`;
3. un **alias**: `[[Deploying]]` coincide con un documento con `aliases: [Deploying]`.

Gana el primer nivel con coincidencias. Si varios documentos coinciden en ese
nivel (dos `deploy.md` en carpetas distintas, por ejemplo), el enlace se marca
como **ambiguo** en lugar de elegir uno en silencio: queda sin resolver y su
campo `ambiguous` lista las rutas candidatas. Para deshacer la ambigüedad,
escribe la ruta o añade un alias. Los enlaces también se resuelven a documentos
obsoletos; su estado se ve en el destino.

**Los backlinks** de un documento son los enlaces que se resuelven a él con
estas reglas (o que son ambiguos y lo incluyen entre los candidatos), no
cualquier enlace cuyo slug coincida por casualidad con su nombre de fichero:
si `[[readme]]` se resuelve a `readme.md`, no es un backlink de
`b/readme.md`. `kb_related_documents` cuenta enlaces y backlinks de la misma
forma.

**Documentos que faltan** (wanted) son destinos a los que no responde ningún
documento visible. `kb_related_documents` sin `file_path` los lista, de más a
menos enlazado, para que un agente vea qué páginas le faltan a la base de
conocimiento. Los destinos ambiguos no cuentan como que faltan: tienen
candidatos.

**Puntuación de relacionados.** `kb_related_documents(file_path)` puntúa cada
vecino:

| Relación | Puntuación | Motivo |
|---|---|---|
| El documento lo enlaza | 1.0 | `links to it` |
| Él enlaza al documento | 0.9 | `links here` |
| Comparten al menos una etiqueta (exacta, sin jerarquía) | 0.3 | `shared tags: a, b` |

Cada tipo cuenta una vez por vecino, así que un documento enlazado en ambos
sentidos que además comparte etiqueta suma 2.2. Los empates se ordenan por
ruta.

## Fechas y orden

Cada documento tiene dos fechas:

| Campo | Origen, por orden |
|---|---|
| `doc_created_at` | front matter `created` / `created_at` / `date`; si no, el valor ya guardado para la ruta (volver a añadirlo lo conserva, un fichero que sustituye a un documento virtual lo conserva, y un documento recreado tras un borrado conserva la fecha del borrado); si no, la fecha de modificación del fichero (watcher) o el momento de la escritura (herramienta) |
| `doc_updated_at` | front matter `updated` / `updated_at`; si no, la fecha de modificación del fichero (watcher) o el momento de la escritura (herramienta) |

**`since` y `until`** filtran por `doc_updated_at`, ambos incluidos. Un `since`
con solo fecha empieza a medianoche UTC; un `until` con solo fecha cubre el día
entero, así que `{"since": "2026-11-01", "until": "2026-11-30"}` es todo
noviembre. Usa horas RFC 3339 para límites más finos.

**`sort`** en `kb_search_documents`:

- `relevance` (por defecto): por puntuación, de mayor a menor;
- `updated` o `created`: más recientes primero, entre los candidatos más
  relevantes (unas cinco veces `limit`, 500 como máximo). Un orden por fecha
  ordena las coincidencias relevantes, no es un listado de los documentos más
  nuevos: para eso está `kb_list_documents`.

Los empates siempre se deshacen por ruta y luego por índice de fragmento, así
que la misma consulta devuelve siempre el mismo orden.

**Decaimiento por antigüedad.** Con `recency_half_life_days: N` (solo con orden
por relevancia), `score = similarity * 0.5^(edad_en_días / N)`, donde la edad se
mide desde `doc_updated_at`. Con `N = 90`, un documento actualizado hace 90 días
conserva la mitad de su similitud, y uno de hace 180 días, una cuarta parte.
`similarity` sigue siendo el coseno sin modificar.

## Obsolescencia

Los agentes no deberían actuar con conocimiento caducado. Un documento cuenta
como **obsoleto** cuando su `status` es `outdated` o `superseded`, o cuando ha
pasado su `valid_until`.

| Estado | Significado |
|---|---|
| `active` | Por defecto; vigente |
| `draft` | Borrador; se busca igual que `active` |
| `outdated` | Ya no es válido |
| `superseded` | Sustituido por `superseded_by` |

- **La búsqueda y el listado por defecto ocultan los obsoletos.**
  `include_outdated: true` los devuelve, cada uno con `outdated: true`, su
  `status` y su `superseded_by`, para que el agente pueda seguir el puntero al
  documento nuevo.
- **`review_by`** no oculta nada: pasada la fecha, los resultados llevan
  `stale: true`, una pista de que conviene revisar el contenido.
- **`kb_get_document`** devuelve siempre el documento con esos campos.
- **`kb_mark_outdated`** pone `outdated`, o `superseded` si se indica
  `superseded_by`. `kb_update_document_metadata` fija cualquier estado y
  fecha.
- **Auditoría.** Cada cambio de estado registra `outdated_by` (quién),
  `outdated_at` (cuándo) y `outdated_reason` (el argumento `reason`). Si el
  estado no cambia, se conserva la auditoría anterior. `updated_by` registra a
  quien hizo la última escritura de cualquier tipo; `created_by` se conserva
  igual que `doc_created_at`, también cuando un documento se recrea tras un
  borrado.

Un `valid_until` o `review_by` con solo fecha surte efecto a medianoche UTC de
ese día.

## Rutas y el watcher

### Rutas canónicas

Cada documento tiene una clave, su ruta relativa a la raíz de la KB:

- separada por `/` (`\` se convierte), limpia (`a/./b` es `a/b`), respetando
  mayúsculas;
- con `.md` añadido salvo que el último segmento ya termine en `.md`,
  `.markdown` o `.mdx` (sin distinguir mayúsculas): `guides/auth` y
  `guides/auth.md` son el mismo documento, `notes/v1.2` es `notes/v1.2.md` y
  `data.txt` es `data.txt.md`, el nombre de fichero que las herramientas han
  escrito siempre;
- se rechazan las rutas absolutas, las letras de unidad, las rutas vacías y las
  que salen de la raíz con `..`.

Antes del esquema v17, `kb_add_document("notes/x")` guardaba las filas como
`notes/x` y escribía el fichero `notes/x.md`, que el watcher indexaba después
como un segundo documento. Ahora ambos son `notes/x.md`. Las lecturas también
prueban la clave antigua, y volver a añadir o borrar el documento la elimina.

### Documentos con fichero y virtuales

| | `origin: file` | `origin: virtual` |
|---|---|---|
| Se crea con | un fichero `.md` en el directorio KB, o `kb_add_document` con un directorio KB configurado | `kb_add_document` con `virtual: true`, sin directorio KB configurado, con una ruta `.markdown` o `.mdx`, o desde fuera del ámbito de servicio |
| Se guarda en | base de datos y fichero | solo base de datos |
| Cambios de metadatos | también reescriben las claves cambiadas del front matter del fichero | solo base de datos |
| Se borra cuando | se borra o se vacía el fichero, o con `kb_delete_document` | solo con `kb_delete_document` |

Una ruta `.markdown` o `.mdx` conserva su extensión y se guarda como documento
virtual, con un aviso: el watcher solo indexa ficheros `.md`. Si más tarde
aparece un fichero `.md` en la ruta de un documento virtual, el watcher indexa
el fichero y el documento pasa a estar respaldado por fichero; conserva la
fecha de creación del documento virtual y el `metadata` pasado a
`kb_add_document`, y toma las etiquetas, el estado y el resto del front matter
del fichero.

### Quién puede tocar los ficheros

Los ficheros del directorio KB pertenecen al ámbito de servicio del servidor:
el watcher los indexa como el principal de servicio. Una herramienta toca el
sistema de ficheros solo cuando quien llama está en la misma org y el mismo
ámbito de escritura que el principal de servicio. En modo de un solo usuario,
y para los miembros de un [equipo](../team-mode/), siempre es así; las
llamadas por stdio de un servidor en modo equipo se ejecutan como la memoria
local de un solo usuario y no lo están.

Para cualquier otro:

- `kb_add_document` guarda un documento virtual, con un aviso;
- `kb_get_document` nunca recurre a leer un fichero;
- `kb_delete_document` borra el documento pero conserva el fichero, con un
  aviso;
- `kb_update_document_metadata` y `kb_mark_outdated` actualizan solo la base
  de datos (`file_updated: false`, con un aviso).

### Qué hace el watcher

- **Indexa** cada fichero `.md` del directorio KB al arrancar y en cada cambio.
  Se saltan los ficheros de más de 500 KB. Los eventos se agrupan: un fichero
  se procesa cuando lleva un breve intervalo sin eventos (300 ms).
- **Salta los ficheros sin cambios** por hash del contenido: si el hash
  guardado coincide, no se regeneran embeddings. Así, volver a procesar un
  fichero que una herramienta acaba de escribir (un documento nuevo o un
  cambio de metadatos) no hace nada.
- **Conserva los metadatos de las herramientas**: el `metadata` pasado a
  `kb_add_document` sobrevive a la reindexación del fichero, igual que la
  fecha de creación y el autor guardados (también al arrancar).
- **Reindexa los documentos antiguos**: un fichero cuyo documento se guardó
  antes de v17 (filas de fragmentos sin fila de documento) se reindexa en el
  siguiente arranque, lo que le da su front matter, etiquetas, enlaces y
  fechas.
- **Reconcilia los borrados** al arrancar: se eliminan los documentos con
  fichero cuyo fichero se borró mientras el servidor estaba parado. La
  reconciliación nunca elimina documentos virtuales, y se omite por completo
  cuando el directorio KB no existe, no se puede leer o no contiene ningún
  `.md`, para que un disco sin montar o vaciado no borre la base de
  conocimiento.
- **Borra** el documento cuando su fichero se borra o se renombra con el
  servidor en marcha, tras el mismo intervalo sin eventos, y solo si el
  fichero sigue sin estar. Por eso los editores que guardan escribiendo un
  fichero temporal y renombrándolo sobre el original no borran el documento; y
  si un documento se recrea en la misma ruta tras un borrado, conserva la
  fecha de creación y el `created_by` del borrado.
- **Borra** el documento de un fichero que se vacía (vacío o con solo
  espacios). Un fichero nuevo vacío no se indexa; los editores que crean un
  fichero vacío y lo escriben justo después quedan cubiertos por el intervalo
  sin eventos.

### Documentos antiguos

Los documentos guardados antes del esquema v17 siguen funcionando sin ningún
paso de migración: la búsqueda los devuelve (`legacy: true`) y
`kb_get_document` devuelve su primer fragmento. No tienen etiquetas, estado ni
fechas, así que los filtros por etiqueta y fecha no los encuentran, el
decaimiento por antigüedad no se les aplica y los órdenes por fecha los ponen
al final. Vuelve a añadirlos con `kb_add_document`, o deja que el watcher
reindexe sus ficheros, para que tengan todos los metadatos.

## Coste de la búsqueda

La búsqueda en la KB usa el operador de coseno exacto de SurrealDB en lugar del
índice aproximado HNSW, para que los filtros de etiquetas, ruta, fechas y
estado devuelvan siempre resultados completos. Su coste crece de forma lineal
con el número de fragmentos de los ámbitos de quien llama (aproximadamente de
10 a 60 ms por cada 3000 fragmentos). Es adecuado para una base de
conocimiento de documentos; un almacén con muchísimos fragmentos lo notará.

## Modo equipo

En [modo equipo](../team-mode/) la base de conocimiento es del equipo:

- las etiquetas, alias y estados son metadatos del equipo, no etiquetas
  personales;
- cualquier miembro puede etiquetar, actualizar, marcar como obsoleto o borrar
  cualquier documento del equipo; `created_by`, `updated_by` y `outdated_by`
  registran quién lo hizo;
- los enlaces, backlinks, relacionados y documentos que faltan solo tienen en
  cuenta los documentos de los ámbitos de quien llama: un enlace nunca revela
  un documento que no puede leer, y un destino fuera de ellos aparece como que
  falta;
- los ficheros del directorio KB del servidor los indexa el watcher como el
  principal de servicio del equipo, así que todos los miembros los ven, y las
  herramientas de cualquier miembro leen y escriben esos ficheros. Las
  llamadas por stdio usan la memoria local de un solo usuario: no ven los
  documentos del equipo, y sus propios documentos son virtuales (ver
  [Quién puede tocar los ficheros](#quién-puede-tocar-los-ficheros)).

Las escrituras siguen las mismas reglas de ámbito que el resto de la memoria.
`kb_add_document` escribe en el ámbito de escritura de quien llama: sustituye
solo la copia de la ruta en ese ámbito, y una copia en otro ámbito legible se
queda (la nueva la oculta para quien llama). `kb_update_document_metadata`,
`kb_mark_outdated` y `kb_delete_document` actúan sobre el documento que
devuelve `kb_get_document` (primero la copia del ámbito de escritura, si no la
de un ámbito legible) y solo en ese ámbito: quien llama puede actualizar o
borrar cualquier documento de un ámbito que puede leer.

## Prompts recomendados

```
Añade este runbook a la base de conocimiento en "ops/runbooks/db-failover.md",
con las etiquetas ops/database y oncall, y enlázalo a [[ops/runbooks/index]].
```

```
Busca en la base de conocimiento cómo rotamos los tokens de API, solo
documentos etiquetados security actualizados este año, priorizando los
recientes.
```

```
Lista todo lo etiquetado ops/deploy que ha cambiado desde el 2026-11-01.
```

```
"guides/deploy-v1.md" ha sido sustituido por "guides/deploy-v2.md": márcalo
como superseded, con el motivo "nuevo pipeline".
```

```
¿A qué documentos enlaza la base de conocimiento que todavía no existen?
```

## Buenas prácticas

- **Rutas**: usa rutas jerárquicas descriptivas (`projects/nombre/tema.md`);
  la ruta es el destino de enlace de último recurso y la clave que usan todas
  las herramientas.
- **Títulos y encabezados**: empieza cada documento con un `# Título`; se
  convierte en el título y se embebe con cada fragmento.
- **Etiquetas**: usa una jerarquía pequeña (`ops/deploy`, `ops/database`) y
  filtra por la etiqueta padre.
- **Enlaces**: enlaza por ruta cuando el nombre de fichero no es único; añade
  `aliases` con los nombres que la gente usa de verdad.
- **Vigencia**: pon `review_by` en los documentos que envejecen (runbooks,
  onboarding); marca como `superseded` los documentos sustituidos en lugar de
  borrarlos, para que los agentes que encuentren el antiguo lleguen al nuevo.
- **Búsqueda**: formula las consultas como preguntas; añade
  `recency_half_life_days` cuando los documentos más nuevos deban ganar.
