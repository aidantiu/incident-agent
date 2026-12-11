# syntax=docker/dockerfile:1
# Build and runtime base images are pinned by digest (updated by Dependabot).
FROM golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
# only the eval baseline is compiled in (shown by the dashboard); the eval cases stay out of the image
COPY evals/embed.go evals/baseline.json ./evals/
ARG REVISION=dev
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w -X main.version=${REVISION}" -o /out/incident-agent ./cmd/incident-agent

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/incident-agent /incident-agent
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/incident-agent"]
CMD ["serve"]
