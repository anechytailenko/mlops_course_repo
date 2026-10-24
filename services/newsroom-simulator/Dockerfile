# newsroom-simulator image (design F11, 5.2, 6.2): the static Go binary on python:3.13-slim with DVC,
# which the corpus button needs (dvc pull at start, dvc add and push after an update). The repository
# parts DVC works on (.dvc, .git read-only, data/external) are mounted at /repo, never copied in.
# Build: docker compose build newsroom-simulator (context services/newsroom-simulator).
FROM golang:1.26.10-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/newsroom-simulator ./cmd/newsroom-simulator

FROM python:3.13.9-slim
COPY dvc/requirements.txt /tmp/dvc-requirements.txt
RUN pip install --no-cache-dir --root-user-action=ignore --no-deps -r /tmp/dvc-requirements.txt \
 && pip check \
 && rm /tmp/dvc-requirements.txt \
 && useradd --uid 10001 --create-home simulator
COPY --from=build /out/ /app/bin/
ENV CORPUS_ROOT=/repo/data/external/guardian \
    DVC_REPO=/repo \
    SECTION_MAP=/app/configs/section_map.yaml \
    SIMULATOR_ADDR=:8000
WORKDIR /repo
USER simulator
EXPOSE 8000
ENTRYPOINT ["/app/bin/newsroom-simulator"]
CMD ["serve"]
