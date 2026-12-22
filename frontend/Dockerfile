FROM node:lts-alpine AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci
COPY . .
RUN npm run build

FROM nginxinc/nginx-unprivileged:alpine
COPY --from=build /app/dist /usr/share/nginx/html

# The entrypoint hook rewrites config.js at start-up and this image runs as
# UID 101, so that one file (and only that one) has to be writable by it.
COPY --from=build --chown=101:0 /app/dist/config.js /usr/share/nginx/html/config.js

# Entrypoint script for runtime config injection
COPY docker-entrypoint.sh /docker-entrypoint.d/40-inject-config.sh

# A template: the entrypoint envsubsts it into conf.d/default.conf at start,
# filling ${NGINX_LOCAL_RESOLVERS} from /etc/resolv.conf. Only defined env
# vars are substituted, so nginx's own $host, $api_backend etc. pass through.
ENV NGINX_ENTRYPOINT_LOCAL_RESOLVERS=1
COPY nginx.conf /etc/nginx/templates/default.conf.template

# The base image lags Alpine's security fixes. Below the build output, so a
# cached layer is not reused for a new version.
USER root
RUN apk upgrade --no-cache
USER 101

EXPOSE 8080
