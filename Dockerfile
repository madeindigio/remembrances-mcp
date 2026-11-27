# Multi-stage for copy surrealdb binaries. Pinned, never :latest. The image
# serves SurrealDB 4 (`surreal`) on a SurrealKV volume; `surreal3` is there
# only for `remembrances-mcp migrate-v4`. A 4.x server must never be started
# on a 3.x volume (SurrealKV would migrate it in place on open), so the
# 00-check-store init script refuses one and prints the migrate-v4 command.
FROM surrealdb/surrealdb:v4.0.1 AS surrealdb-builder
FROM surrealdb/surrealdb:v3.3.5 AS surrealdb3-builder

FROM ollama/ollama:latest
COPY --from=surrealdb-builder /surreal /usr/local/bin/surreal
COPY --from=surrealdb3-builder /surreal /usr/local/bin/surreal3

RUN apt-get update && apt-get install -y xz-utils && apt-get clean && rm -rf /var/lib/apt/lists/*

# Install s6-overlay
ARG S6_OVERLAY_VERSION=v3.2.1.0

ADD https://github.com/just-containers/s6-overlay/releases/download/v3.2.1.0/s6-overlay-noarch.tar.xz /tmp/
ADD https://github.com/just-containers/s6-overlay/releases/download/v3.2.1.0/s6-overlay-x86_64.tar.xz /tmp/
RUN tar -C / -Jxvf /tmp/s6-overlay-noarch.tar.xz
RUN tar -C / -Jxvf /tmp/s6-overlay-x86_64.tar.xz
RUN rm -rf /tmp/*

# Copy Remembrances-MCP binary
COPY dist/remembrances-mcp /usr/local/bin/remembrances-mcp

# Copy configuration and s6 scripts
COPY docker-scripts/ /

# Permissions for s6 scripts
RUN chmod +x /etc/cont-init.d/00-check-store && \
    chmod +x /etc/cont-init.d/01-ollama-pull && \
    chmod +x /etc/services.d/ollama/run && \
    chmod +x /etc/services.d/remembrances/run

# Expose necessary ports (as remembrances has SSE, HTTP, unicorn beyond stdio)
EXPOSE 11434 3000 8080 8000

# The datastore, and what to print when it is a 3.x one. A failing init script
# stops the container (S6_BEHAVIOUR_IF_STAGE2_FAILS=2) instead of starting a
# 4.x server on it.
ENV REMEMBRANCES_SURREAL_STORE=/data/database.db \
    S6_BEHAVIOUR_IF_STAGE2_FAILS=2 \
    REMEMBRANCES_DOCKER_MIGRATE_HINT="docker run --rm -v <your /data volume>:/data -e REMEMBRANCES_MIGRATE_SOURCE_PASS=root --entrypoint /usr/local/bin/remembrances-mcp <this image> migrate-v4 --source {source} --target {target} --surreal3-binary /usr/local/bin/surreal3 --surreal4-binary /usr/local/bin/surreal --source-user root   # then run the image with -e REMEMBRANCES_SURREAL_STORE={target}"

# ENTRYPOINT s6-init to manage processes
ENTRYPOINT ["/init"]
