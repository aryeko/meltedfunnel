FROM golang:1.27.5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -o /out/ ./cmd/server ./cmd/bench

FROM gcr.io/distroless/static-debian13:nonroot AS bench
COPY --from=build /out/bench /bench
ENTRYPOINT ["/bench"]

FROM gcr.io/distroless/static-debian13:nonroot AS server
COPY --from=build /out/server /server
ENTRYPOINT ["/server"]
