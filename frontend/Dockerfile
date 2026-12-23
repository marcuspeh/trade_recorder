# Multi-stage build: Vite -> nginx static host + reverse proxy.
#
# Build-time args:
#   VITE_API_URL  Base URL the browser hits for API requests. The default
#                 ("/api") is a relative path that nginx proxies to the
#                 backend over the docker network (or host via
#                 `host.docker.internal`, mapped by extra_hosts in
#                 docker-compose.yml — see there).
#
# Runtime:
#   - nginx serves the built SPA on container port 80.
#   - /api/* is reverse-proxied to ${BACKEND_UPSTREAM} (envsubst'd into
#     nginx.conf at container start) with the /api prefix preserved: the
#     backend serves all routes under /api/v1/..., so a request to
#     /api/v1/trackers must reach <BACKEND_UPSTREAM>/api/v1/trackers.
#     The browser therefore only ever talks to a single origin and no
#     CORS configuration is needed.
#
# Default runtime env (set in docker-compose.yml):
#   BACKEND_UPSTREAM=http://trade_tracker:8000/
# Override at `docker run` time with `-e BACKEND_UPSTREAM=...` to point
# at a backend running on the host (e.g.
# `http://host.docker.internal:8000/`; on Linux add
# `--add-host=host.docker.internal:host-gateway` to `docker run`, while
# docker-compose.yml maps it automatically). BACKEND_UPSTREAM must be
# scheme://host[:port] with no path component; http:// or https:// is
# required. Trailing slash(es) are stripped at container start, and the
# container exits non-zero with an error if a path remains or the scheme
# is missing, so the /api prefix is never rewritten away.
#
# Image is HEALTHCHECK'd on GET / (the SPA index.html).

ARG VITE_API_URL=/api

FROM node:20-alpine AS build
WORKDIR /app

ARG VITE_API_URL
ENV VITE_API_URL=${VITE_API_URL}

COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund

COPY tsconfig.json vite.config.ts tailwind.config.ts postcss.config.js index.html ./
COPY src ./src

RUN npm run build

FROM nginx:1.27-alpine

# Install envsubst (provided by gettext) and curl (for healthcheck).
RUN apk add --no-cache gettext curl

COPY --from=build /app/dist /usr/share/nginx/html
COPY nginx.conf /etc/nginx/templates/default.conf.template

# Defaults baked into the runtime image. Override via `-e BACKEND_UPSTREAM=...`.
ENV BACKEND_UPSTREAM=http://trade_tracker:8000/

# Healthcheck hits / on the SPA (index.html is served with 200).
HEALTHCHECK --interval=30s --timeout=5s --retries=3 \
    CMD curl -fsS http://127.0.0.1/ || exit 1

EXPOSE 80

# Validate and normalize BACKEND_UPSTREAM before envsubst: default empty to
# http://trade_tracker:8000, require an http:// or https:// scheme, strip
# trailing slash(es), and reject any remaining path component (anything after
# scheme://host[:port] containing "/"). nginx's proxy_pass replaces the
# matched location prefix (/api/) when its target carries a URI part — even a
# lone "/" — so the template must be rendered with a bare scheme://host:port;
# nginx then forwards the original /api/v1/... URI unchanged. Then render
# only ${BACKEND_UPSTREAM} into the nginx template (leaving nginx's own
# $host / $remote_addr / $uri variables intact).
CMD ["sh", "-ec", "upstream=\"${BACKEND_UPSTREAM:-http://trade_tracker:8000}\"; case \"$upstream\" in http://*|https://*) ;; *) echo \"ERROR: BACKEND_UPSTREAM must start with http:// or https:// (got '$upstream')\" >&2; exit 1 ;; esac; scheme=\"${upstream%%://*}\"; authority=\"${upstream#*://}\"; while [ \"${authority%/}\" != \"$authority\" ]; do authority=\"${authority%/}\"; done; case \"$authority\" in \"\"|*/*) echo \"ERROR: BACKEND_UPSTREAM must be scheme://host[:port] with no path component (got '$upstream')\" >&2; exit 1 ;; esac; export BACKEND_UPSTREAM=\"${scheme}://${authority}\"; envsubst '$BACKEND_UPSTREAM' < /etc/nginx/templates/default.conf.template > /etc/nginx/conf.d/default.conf && exec nginx -g 'daemon off;'"]
