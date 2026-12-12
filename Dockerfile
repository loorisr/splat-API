# CPU target for signalserver (-march). The default runs on any x86-64 CPU from
# ~2009 on (SSE4.2). Use x86-64-v3 for AVX2 CPUs, or alderlake for an Intel N100.
ARG SIGNALSERVER_ARCH=x86-64-v2

FROM golang:1.27-alpine3.25 AS builder
WORKDIR /build
COPY backend/ .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /build/server .

FROM node:24-alpine3.25 AS ui
WORKDIR /build
RUN npm install -g pnpm@11
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY index.html vite.config.ts tsconfig.json tsconfig.app.json tsconfig.node.json ./
COPY public/ public/
COPY src/ src/
RUN pnpm build

FROM alpine:3.25 AS signalserver
ARG SIGNALSERVER_ARCH

RUN apk add --no-cache \
    git \
    cmake \
    build-base \
    spdlog-dev \
    gdal-dev

WORKDIR /build

RUN git clone --depth 1 https://github.com/loorisr/Signal-Server.git .
RUN cmake -DSIGNALSERVER_ARCH="${SIGNALSERVER_ARCH}" src && make -j"$(nproc)"

FROM alpine:3.25
RUN apk add --no-cache \
    gdal \
    spdlog \
    ca-certificates

RUN addgroup -g 1000 appuser && adduser -u 1000 -G appuser -D appuser

WORKDIR /app

COPY --from=builder /build/server /app/server
COPY --from=signalserver /build/signalserver /app/signalserver
COPY --from=ui /build/app/ui /app/app/ui

RUN chmod +x /app/server /app/signalserver && \
    chown -R appuser:appuser /app

USER appuser

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=10s --retries=3 \
  CMD wget -q --spider http://localhost:8080/health || exit 1

CMD ["/app/server"]
