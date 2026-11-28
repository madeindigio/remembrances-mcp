---
title: "SurrealDB 4.x y actualización desde 3.x"
linkTitle: "SurrealDB 4"
weight: 3
description: >
  Versiones de SurrealDB soportadas, configuración embebida y externa, y cómo mover un datastore 3.x a SurrealDB 4
---

Remembrances guarda todo (facts, vectores, base de conocimiento, grafo,
eventos, índice de código) en SurrealDB. Desde esta versión funciona **solo con
SurrealDB 4.x**, tanto embebido como contra un servidor externo. Esta página
explica qué está soportado, cómo configurar cada modo y cómo mover un datastore
3.x existente (todo lo escrito por v2.5.x y anteriores).

## Matriz de soporte

| Modo | Se configura con | SurrealDB soportado | Motor de almacenamiento |
|---|---|---|---|
| Embebido (en proceso) | `db-path` | 4.0.1 (incluido) | SurrealKV |
| Servidor externo | `surrealdb-url` | 4.x | el que use el servidor |

Ya no soportado:

- **Stores embebidos 3.x**: un store RocksDB (lo que creaba una ruta simple en
  `db-path` hasta v2.5.x) o un store SurrealKV escrito por 3.x. El servidor los
  rechaza al arrancar, sin tocar los ficheros, y remite a `remembrances-mcp migrate-v4`.
- **Servidores externos anteriores a 4.0**, 3.3.x incluido. El servidor se niega
  a conectar y remite a `migrate-v4` o al procedimiento de export/import de abajo.
- Datastores SurrealDB 2.x, que ya estaban en retirada en la línea 3.x.

## Modo embebido

El motor embebido es SurrealDB 4.0.1 y guarda los datos en SurrealKV.
SurrealDB 4 eliminó RocksDB, así que una ruta simple, `surrealkv://` y
`file://` abren SurrealKV (`rocksdb://` se sigue aceptando y también abre
SurrealKV).

```yaml
# config.yaml
db-path: "~/.remembrances/remembrances4.db"      # ruta simple: SurrealKV
# db-path: "surrealkv:///data/remembrances.db"   # explícito, mismo motor
surrealdb-namespace: "test"
surrealdb-database: "test"
```

```bash
remembrances-mcp --db-path ~/.remembrances/remembrances4.db
# o
GOMEM_DB_PATH=surrealkv:///data/remembrances.db remembrances-mcp
```

Un datastore embebido admite un solo proceso a la vez. Los comandos que lo
abren directamente (`team ... --offline`, `migrate-v4`, `repair-v13`) necesitan
el servidor parado.

### Por qué se rechazan los stores 3.x

SurrealKV en SurrealDB 4.0.1 migra un store **in situ** en cuanto lo abre: los
ficheros RocksDB se mueven a `_rocksdb_backup/` y un store SurrealKV 3.x se
reescribe de forma que 3.x ya no puede abrirlo. Para que eso no ocurra sin
avisar, Remembrances clasifica la ruta *antes* de abrirla y rechaza cualquiera
de los dos tipos de store 3.x. Los ficheros quedan idénticos byte a byte.

Puedes ejecutar la misma detección a mano:

```bash
remembrances-mcp check-store ~/.remembrances/remembrances.db
echo $?   # 0: SurrealDB 4 puede abrirlo, 3: store 3.x, 4: directorio no reconocido
```

## Modo servidor externo

Apunta Remembrances a un servidor SurrealDB 4.x:

```yaml
# config.yaml
surrealdb-url: "ws://localhost:8000"
surrealdb-user: "root"
surrealdb-pass: "root"
surrealdb-namespace: "test"
surrealdb-database: "test"
```

```bash
# Un servidor 4.x local para pruebas
surreal start --user root --pass root surrealkv:///var/lib/surreal/data

remembrances-mcp --surrealdb-url ws://localhost:8000 \
  --surrealdb-user root --surrealdb-pass root
```

Si `surrealdb-url` está definido se usa el servidor remoto; si no, `db-path`
selecciona el motor embebido. `surrealdb-start-cmd` sigue pudiendo arrancar un
servidor cuando falla la primera conexión.

## Actualizar desde v2.5.x y anteriores

### Antes de empezar

1. **Ejecuta antes cualquier reparación v13 pendiente con v2.5.1.** Si v2.5.x
   avisa al arrancar con `N hidden rows found from an older version`, o
   `/health` responde `degraded: v13-repair-needed`, ejecuta la reparación con
   el binario v2.5.1 antes de actualizar:

   ```bash
   remembrances-mcp repair-v13 --dry-run   # v2.5.1, servidor parado
   remembrances-mcp repair-v13
   ```

2. **Para Remembrances.** Nada puede tener abierto el datastore durante el traslado.
3. **Ten disco libre.** Para un store embebido, `migrate-v4` necesita en el pico
   unas 3,3 veces el tamaño del store (ver `migrate-v4 --help`).
4. **Consigue dos binarios `surreal`**: uno 3.x (3.2 o posterior) para exportar
   y uno 4.x para importar. Las imágenes Docker ya traen ambos (3.3.5 y 4.0.1).

### Datastore embebido: `migrate-v4`

`migrate-v4` nunca abre ni modifica el origen. Hace lo siguiente:

1. copia el origen a `<source>.backup-<marca de tiempo UTC>` y comprueba el
   sha256 de cada fichero;
2. exporta una copia de trabajo del backup con el binario 3.x;
3. importa el volcado en un store SurrealKV 4 **nuevo** en `--target` (que no
   debe existir) con el binario 4.x;
4. compara el número de filas de cada tabla, más una búsqueda vectorial (KNN)
   y una de texto completo en ambos lados, y escribe un informe JSON junto al
   destino (`<target>.migrate-v4-report.json`).

Paso a paso:

```bash
# 1. Comprobar requisitos e imprimir el plan. No se escribe nada.
remembrances-mcp migrate-v4 \
  --source ~/.remembrances/remembrances.db \
  --target ~/.remembrances/remembrances4.db \
  --surreal3-binary /opt/surreal-3.3.5/surreal \
  --surreal4-binary /opt/surreal-4.0.1/surreal \
  --dry-run

# 2. Ejecutarlo.
remembrances-mcp migrate-v4 \
  --source ~/.remembrances/remembrances.db \
  --target ~/.remembrances/remembrances4.db \
  --surreal3-binary /opt/surreal-3.3.5/surreal \
  --surreal4-binary /opt/surreal-4.0.1/surreal

# 3. Apuntar db-path al destino y arrancar el servidor.
remembrances-mcp --db-path ~/.remembrances/remembrances4.db
```

Conserva el store original y el backup hasta que estés conforme con el nuevo.
Flags útiles: `--work-dir` (volcados y copia de trabajo, por defecto junto al
destino) y `--report` (ruta del informe).

Un store local que ya define usuarios root (por ejemplo uno que corrió bajo
`surreal start --user ... --pass ...`) rechaza las credenciales temporales.
Pasa uno de sus usuarios root con `--source-user` y dónde está la contraseña
con `--source-pass` (ver [Contraseñas](#contraseñas)). `migrate-v4` nunca
recurre a acceso sin autenticación.

#### En Docker

Las imágenes nunca abren un volumen 3.x: al arrancar imprimen el comando exacto
para sus propias rutas. Para las imágenes CPU y CUDA:

```bash
docker run --rm -v <tu volumen /data>:/data \
  --entrypoint /app/remembrances-mcp <imagen> migrate-v4 \
  --source /data/remembrances.db --target /data/remembrances4.db \
  --surreal3-binary /usr/local/bin/surreal3 --surreal4-binary /usr/local/bin/surreal4
# después ejecuta la imagen con -e GOMEM_DB_PATH=surrealkv:///data/remembrances4.db
```

Para la imagen todo en uno (con `surreal` y Ollama dentro), cuyo store 3.x se
creó con el usuario root `root`:

```bash
docker run --rm -v <tu volumen /data>:/data -e REMEMBRANCES_MIGRATE_SOURCE_PASS=root \
  --entrypoint /usr/local/bin/remembrances-mcp <imagen> migrate-v4 \
  --source /data/database.db --target /data/database4.db \
  --surreal3-binary /usr/local/bin/surreal3 --surreal4-binary /usr/local/bin/surreal --source-user root
# después ejecuta la imagen con -e REMEMBRANCES_SURREAL_STORE=/data/database4.db
```

Añade `--dry-run` para ver antes el plan.

#### Actualización in situ (no recomendada)

`--in-place-experimental` deja que un binario 4.x actualice el propio store,
RocksDB o SurrealKV 3.x, después del backup verificado. Es la actualización
experimental y **de un solo sentido** de SurrealDB: el backup es tu única
vuelta atrás. Prefiere el export/import por defecto.

### Servidor externo 3.x

Remembrances no conecta con un servidor 3.x, así que primero mueve los datos a
un servidor 4.x:

1. Para Remembrances (tras cualquier `repair-v13` pendiente con v2.5.1).
2. Haz un backup en el servidor: `surreal export` de cada namespace y base de
   datos, o un snapshot del almacenamiento del servidor. `migrate-v4` no hace
   backup de un servidor remoto.
3. Arranca un servidor SurrealDB 4.x nuevo.
4. Copia los datos, con `migrate-v4`:

   ```bash
   REMEMBRANCES_MIGRATE_SOURCE_PASS=... REMEMBRANCES_MIGRATE_TARGET_PASS=... \
   remembrances-mcp migrate-v4 --source ws://old:8000 --target ws://new:8000 \
     --source-user root --target-user root --i-have-a-backup
   ```

   o a mano, con `surreal export` en el servidor 3.x y `surreal import` en el
   4.x, para cada namespace y base de datos.
5. Apunta `surrealdb-url` al servidor 4.x y arranca Remembrances.

Dos salvedades de export/import en origen: los valores de tabla de un volcado
3.x se pierden, y una importación con cualquier fallo se rechaza entera
(HTTP 422).

### Contraseñas

`--source-pass` y `--target-pass` indican **dónde** está una contraseña, nunca
la contraseña: `env:<VAR>` o `file:<ruta>` (el fichero debe tener modo 0600).
Por defecto leen `REMEMBRANCES_MIGRATE_SOURCE_PASS` y
`REMEMBRANCES_MIGRATE_TARGET_PASS`. Una contraseña literal en la línea de
comandos se rechaza.

```bash
remembrances-mcp migrate-v4 ... --source-pass file:/run/secrets/surreal3-root
```

### Qué cambia después del traslado

- **La migración de esquema v16** se ejecuta en el primer arranque con 4.x.
  Registra la versión mayor del motor en `schema_version` y reconstruye los
  índices de texto completo, porque SurrealDB 4 cambió la puntuación BM25.
- **Cambian las puntuaciones de búsqueda.** Las puntuaciones BM25 difieren de
  3.x. La relevancia de la búsqueda de eventos se ha reajustado
  (`0.4 * s/(s+1) + 0.6 * cosine`, siempre en [0, 1]); las puntuaciones y, en
  algunos casos, el orden de los resultados difieren de versiones anteriores.
- La migración de esquema v15 (tablas del modo equipo) también se ejecuta si
  no se había aplicado; ver [Modo equipo](../team-mode/).

## Solución de problemas

### "this datastore is a RocksDB store written by SurrealDB 3.x ..."

```text
this datastore is a RocksDB store written by SurrealDB 3.x, which the SurrealDB 4 engine cannot open;
it was not modified. Run `remembrances-mcp migrate-v4 --source <db path> --target <new db path>` ...
```

`db-path` apunta a un store embebido creado por v2.5.x o anterior con una ruta
simple. No se ha cambiado nada. Ejecuta `migrate-v4` como se describe arriba y
apunta `db-path` al nuevo destino.

### "this datastore was written by SurrealDB 3.x and cannot be opened ..."

Un store SurrealKV escrito por 3.x. Misma solución: `migrate-v4` (o, tras un
backup, `migrate-v4 --in-place-experimental`).

### El contenedor Docker se para con "This datastore was written by SurrealDB 3.x and this image runs SurrealDB 4"

El volumen contiene un store 3.x. Copia el comando que imprimió el contenedor
(coincide con sus rutas), o usa los [comandos Docker](#en-docker) de arriba.

### El servidor rechaza un SurrealDB remoto anterior a 4.0

Lleva los datos del servidor a 4.x siguiendo [Servidor externo 3.x](#servidor-externo-3x)
y apunta `surrealdb-url` al servidor nuevo.

### `migrate-v4` se niega a empezar

- *no hay disco libre suficiente*: libera unas 3,3 veces el tamaño del store,
  o pon `--work-dir` y `--target` en otro sistema de ficheros.
- *el destino existe*: `--target` debe ser una ruta nueva.
- *autenticación rechazada en un store local*: pasa `--source-user` y
  `--source-pass` con uno de los usuarios root del store.
- *contraseña literal rechazada*: usa `env:<VAR>` o `file:<fichero 0600>`.

## Ver también

- [Configuración](../configuration/) - todas las opciones
- [Modo equipo](../team-mode/) - una memoria compartida para un equipo
- [Solución de problemas](../troubleshooting/)
