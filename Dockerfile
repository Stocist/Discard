# Stage 1: Build frontend
FROM --platform=$BUILDPLATFORM node:24.24.0-alpine3.24 AS frontend
WORKDIR /app/web
COPY web/package*.json ./
RUN npm install --global npm@11.21.3 && npm ci
COPY web/ ./
RUN npm run build

# Stage 2: Build Go binary with embedded frontend
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.24 AS backend
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=frontend /app/web/build ./internal/frontend/build
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o discard ./cmd/discard

# Stage 3: Minimal runtime
FROM alpine:3.24.4
RUN apk add --no-cache ca-certificates ffmpeg libwebp-tools yt-dlp
WORKDIR /app
COPY --from=backend /app/discard /app/discard
EXPOSE 4000
CMD ["/app/discard"]
