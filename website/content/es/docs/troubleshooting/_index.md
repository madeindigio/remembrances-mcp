---
title: "Solución de Problemas"
linkTitle: "Troubleshooting"
weight: 40
description: >
  Problemas comunes y soluciones para Remembrances MCP
---

## Problemas de Instalación

### La Compilación Falla con Errores de llama.cpp

**Problema**: El proceso de compilación falla al compilar las dependencias de llama.cpp.

**Soluciones**:

1. **Asegúrate de tener las herramientas de compilación necesarias**:
   ```bash
   # Ubuntu/Debian
   sudo apt-get install build-essential cmake

   # macOS
   xcode-select --install

   # Fedora
   sudo dnf install gcc-c++ cmake
   ```

2. **Verifica la versión de Go** (requiere Go 1.24+):
   ```bash
   go version
   ```

3. **Limpia y recompila**:
   ```bash
   make clean
   make build
   ```

### Falta Soporte de GPU

**Problema**: La aceleración GPU no funciona aunque tengas una GPU compatible.

**Soluciones**:

1. **NVIDIA (CUDA)**:
   ```bash
   # Verificar instalación de CUDA
   nvidia-smi
   nvcc --version
   
   # Asegúrate de que el toolkit CUDA está instalado
   # Ubuntu/Debian
   sudo apt-get install nvidia-cuda-toolkit
   ```

2. **AMD (ROCm)**:
   ```bash
   # Verificar instalación de ROCm
   rocm-smi
   
   # Instalar ROCm si falta
   # Sigue las instrucciones en https://rocm.docs.amd.com/
   ```

3. **Apple Silicon (Metal)**:
   Metal debería funcionar automáticamente en macOS con Apple Silicon. Asegúrate de estar ejecutando la compilación nativa ARM64.

## Problemas en Tiempo de Ejecución

### Errores de Falta de Memoria (OOM)

**Problema**: El servidor se cuelga con errores de memoria al procesar embeddings.

**Soluciones**:

1. **Reduce las capas GPU**:
   ```bash
   # Usa menos capas GPU
   --gguf-gpu-layers 16  # en lugar de 32
   
   # O desactiva GPU completamente
   --gguf-gpu-layers 0
   ```

2. **Usa un modelo más pequeño**:
   - Cambia de `nomic-embed-text-v1.5` a `all-MiniLM-L6-v2`
   - Usa una versión más cuantizada (Q4_K_M en lugar de Q8_0)

3. **Reduce el tamaño de lote** (si aplica):
   ```bash
   --gguf-batch-size 256  # el valor por defecto suele ser mayor
   ```

### El Modelo No Carga

**Problema**: El servidor no arranca con errores de "modelo no encontrado" o similares.

**Soluciones**:

1. **Verifica la ruta del archivo y permisos**:
   ```bash
   ls -lh ./model.gguf
   chmod +r ./model.gguf
   ```

2. **Verifica que el archivo del modelo no esté corrupto**:
   ```bash
   # Comprueba que el tamaño del archivo coincide con lo esperado
   ls -lh ./model.gguf
   
   # Vuelve a descargar si es necesario
   wget https://huggingface.co/nomic-ai/nomic-embed-text-v1.5-GGUF/resolve/main/nomic-embed-text-v1.5.Q4_K_M.gguf
   ```

3. **Usa ruta absoluta**:
   ```bash
   --gguf-model-path /ruta/completa/al/model.gguf
   ```

### Rendimiento Lento

**Problema**: La generación de embeddings o la búsqueda es más lenta de lo esperado.

**Soluciones**:

1. **Activa la aceleración GPU**:
   ```bash
   --gguf-gpu-layers 32
   ```

2. **Aumenta el número de hilos**:
   ```bash
   --gguf-threads 8  # ajusta según el número de núcleos de tu CPU
   ```

3. **Usa un modelo más rápido**:
   - `all-MiniLM-L6-v2` es significativamente más rápido que `nomic-embed-text-v1.5`

4. **Verifica el throttling térmico**:
   ```bash
   # Monitoriza temperaturas de CPU/GPU
   # NVIDIA
   nvidia-smi -l 1
   
   # CPU
   sensors  # Linux
   ```

## Problemas de Base de Datos

### "this datastore is a RocksDB store written by SurrealDB 3.x" / "this datastore was written by SurrealDB 3.x"

**Problema**: El servidor no arranca y muestra uno de estos mensajes.

**Causa**: `db-path` apunta a un datastore embebido creado por v2.5.x o
anterior (SurrealDB 3.x). Esta versión embebe SurrealDB 4, que reescribiría ese
store de forma irreversible al abrirlo, así que se rechaza antes de abrirlo.
Los ficheros no se han modificado.

**Solución**: Muévelo con `migrate-v4` y apunta `db-path` al nuevo store:

```bash
remembrances-mcp migrate-v4 --source ./remembrances.db --target ./remembrances4.db \
  --surreal3-binary /opt/surreal-3.3.5/surreal --surreal4-binary /opt/surreal-4.0.1/surreal --dry-run
```

Ver [SurrealDB 4](../surrealdb/) para el procedimiento completo, los comandos
Docker y el procedimiento para servidores remotos. `remembrances-mcp check-store <ruta>`
indica qué tipo de store hay en una ruta (salida 0: SurrealDB 4, 3: 3.x, 4: no reconocido).

### Servidor SurrealDB remoto rechazado

**Problema**: El servidor se niega a conectar con un SurrealDB remoto, con un error
que empieza por `the remote SurrealDB server runs 3.x; Remembrances needs SurrealDB 4`.

**Causa**: Los servidores remotos deben ser SurrealDB 4.x; los servidores 3.x ya no están soportados.

**Solución**: Mueve los datos a un servidor 4.x (`migrate-v4` con endpoints `ws://`,
o `surreal export` / `surreal import`) y apunta `surrealdb-url` a él. Ver
[SurrealDB 4](../surrealdb/#servidor-externo-3x).

### La Conexión a la Base de Datos Falla

**Problema**: No se puede conectar a SurrealDB (embebida o externa).

**Soluciones**:

1. **Para base de datos embebida**:
   ```bash
   # Verifica permisos del archivo
   ls -la ./remembrances.db
   
   # Asegúrate de que el directorio existe y tiene permisos de escritura
   mkdir -p ./data
   chmod 755 ./data
   --db-path ./data/remembrances.db
   ```

2. **Para SurrealDB externa**:
   ```bash
   # Verifica que SurrealDB (se requiere 4.x) está ejecutándose
   curl http://localhost:8000/health
   curl http://localhost:8000/version
   
   # Comprueba los parámetros de conexión
   --surrealdb-url ws://localhost:8000
   --surrealdb-user root
   --surrealdb-pass root
   ```

### Corrupción de Base de Datos

**Problema**: Errores de base de datos o datos inconsistentes después de un crash.

**Soluciones**:

1. **Respalda y recrea**:
   ```bash
   # Respalda datos existentes (el datastore es un directorio)
   cp -a ./remembrances.db ./remembrances.db.backup
   
   # Elimina base de datos corrupta
   rm -rf ./remembrances.db
   
   # Reinicia - creará una base de datos nueva
   ./remembrances-mcp --gguf-model-path ./model.gguf
   ```

2. **Ejecuta con logging de debug** para identificar problemas:
   ```bash
   --log-level debug
   ```

## Problemas de Conexión MCP

### Claude Desktop No Conecta

**Problema**: Claude Desktop no reconoce o no conecta con Remembrances MCP.

**Soluciones**:

1. **Verifica la ubicación del archivo de configuración**:
   - macOS: `~/Library/Application Support/Claude/claude_desktop_config.json`
   - Linux: `~/.config/claude/claude_desktop_config.json`

2. **Verifica la sintaxis JSON**:
   ```bash
   # Valida JSON
   cat ~/.config/claude/claude_desktop_config.json | python -m json.tool
   ```

3. **Usa rutas absolutas** en la configuración:
   ```json
   {
     "mcpServers": {
       "remembrances": {
         "command": "/usr/local/bin/remembrances-mcp",
         "args": [
           "--gguf-model-path",
           "/home/usuario/models/nomic-embed-text-v1.5.Q4_K_M.gguf"
         ]
       }
     }
   }
   ```

4. **Reinicia Claude Desktop** después de cambios en la configuración.

### Problemas de MCP Streamable HTTP / API HTTP

**Problema**: No se puede conectar vía MCP Streamable HTTP (tools MCP) o la API JSON HTTP.

**Soluciones**:

1. **Verifica si el puerto está en uso**:
   ```bash
   # Verificar disponibilidad del puerto
   lsof -i :3000  # MCP Streamable HTTP por defecto
   lsof -i :8080  # HTTP por defecto
   ```

2. **Usa un puerto diferente**:
   ```bash
   --mcp-http --mcp-http-addr "127.0.0.1:3001"
   --http --http-addr "127.0.0.1:8081"
   ```

3. **Verifica la configuración del firewall** (solo para un servidor con
   autenticación, como el [modo equipo](../team-mode/) detrás de TLS):
   ```bash
   # Permitir puerto (Linux con ufw)
   sudo ufw allow 443/tcp
   ```

### "refusing to serve without authentication on a non-loopback address"

**Problema**: El servidor termina al arrancar con este error.

**Causa**: `mcp-http-addr` o `http-addr` escucha en todas las interfaces o en
una dirección pública (`3000`, `:3000`, `:8080`, `0.0.0.0:...`) y no hay ningún
proveedor de autenticación cargado. Es un cambio incompatible deliberado.

**Soluciones** (de mejor a peor):

1. Úsalo como memoria compartida con autenticación: `--team-mode` (ver [Modo equipo](../team-mode/)).
2. Para uso local, enlaza loopback: `--mcp-http-addr 127.0.0.1:3000 --http-addr 127.0.0.1:8080`.
3. Solo en una máquina privada: `--insecure-no-auth` (`GOMEM_INSECURE_NO_AUTH=true`).

### 503 "team mode is on but no team exists yet"

**Problema**: Todas las peticiones salvo `GET /health` responden `503 Service Unavailable`.

**Causa**: El modo equipo está activo (las imágenes Docker lo traen por defecto) pero no se ha creado el equipo.

**Solución**: Crea el equipo en el servidor, con el usuario del servidor:

```bash
remembrances-mcp team init --name "Acme"
# Docker
docker exec remembrances-mcp remembrances-mcp team init --name "Acme"
```

### 401 del endpoint MCP en modo equipo

**Problema**: El cliente MCP es rechazado.

**Soluciones**: Envía el token como `Authorization: Bearer rmt_...` (ver
[Modo equipo: conectar clientes MCP](../team-mode/#conectar-clientes-mcp));
comprueba con `remembrances-mcp team token list` que el token no está revocado
ni caducado. Revocar un token revoca también los tokens canjeados con sus invitaciones.

## Problemas de Embeddings

### Resultados de Búsqueda Inconsistentes

**Problema**: Los resultados de búsqueda varían o no coinciden con el contenido esperado.

**Soluciones**:

1. **Asegura un modelo de embeddings consistente** - no mezcles embeddings de diferentes modelos

2. **Verifica que las dimensiones de embeddings coincidan**:
   - `nomic-embed-text-v1.5`: 768 dimensiones
   - `all-MiniLM-L6-v2`: 384 dimensiones

3. **Re-indexa después de cambiar de modelo**:
   ```bash
   # Puede que necesites re-generar embeddings de todo el contenido si cambias de modelo
   ```

### Los Embeddings No Se Generan

**Problema**: El contenido se almacena pero los embeddings están vacíos o faltan.

**Soluciones**:

1. **Verifica la configuración del embedder**:
   ```bash
   # Verifica que el modelo está especificado
   --gguf-model-path ./model.gguf
   # O
   --ollama-model nomic-embed-text
   # O
   --openai-key sk-xxx
   ```

2. **Activa logging de debug**:
   ```bash
   --log-level debug
   ```

## Obtener Ayuda

Si sigues experimentando problemas:

1. **Revisa los logs** con modo debug:
   ```bash
   --log-level debug
   ```

2. **Busca issues existentes** en [GitHub Issues](https://github.com/madeindigio/remembrances-mcp/issues)

3. **Abre un nuevo issue** con:
   - Sistema operativo y versión
   - Versión de Go (`go version`)
   - Tipo de GPU (si aplica)
   - Mensaje de error completo
   - Pasos para reproducir

## Ver También

- [Primeros Pasos](../getting-started/) - Guía de instalación
- [Configuración](../configuration/) - Opciones de configuración
- [SurrealDB 4](../surrealdb/) - Versiones soportadas y actualización de datastores 3.x
- [Modo equipo](../team-mode/) - Memoria compartida con tokens de equipo
- [Modelos GGUF](../gguf-models/) - Selección y optimización de modelos