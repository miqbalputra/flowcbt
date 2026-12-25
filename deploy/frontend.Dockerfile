# Build context: root repo
# docker build -f deploy/frontend.Dockerfile .
FROM node:20-alpine AS build
WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci --no-audit --no-fund
# Copy selektif agar node_modules/dist lokal tidak masuk ke image build.
COPY frontend/index.html frontend/tsconfig.json frontend/vite.config.ts ./
COPY frontend/src ./src
COPY frontend/public ./public
WORKDIR /src
COPY scripts/make-icons.sh scripts/icons.b64.txt scripts/
RUN sh scripts/make-icons.sh && sh scripts/make-icons.sh --check
WORKDIR /src/frontend
RUN npm run build

FROM nginx:1.27-alpine
COPY --from=build /src/frontend/dist /usr/share/nginx/html
COPY deploy/nginx.conf /etc/nginx/conf.d/default.conf
EXPOSE 80
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1/healthz || exit 1
