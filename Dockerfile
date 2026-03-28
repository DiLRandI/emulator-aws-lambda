FROM golang:1.25-bookworm AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /out/lambdad ./cmd/lambdad

FROM debian:bookworm-slim

RUN useradd --system --uid 10001 --create-home appuser
WORKDIR /app
COPY --from=build /out/lambdad /usr/local/bin/lambdad
RUN mkdir -p /var/lib/lambdad && chown -R appuser:appuser /var/lib/lambdad

USER appuser
EXPOSE 3002
ENTRYPOINT ["/usr/local/bin/lambdad"]
