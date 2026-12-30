FROM node:22 AS web
WORKDIR /src
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web ./
RUN npm run build

FROM node:22 AS sdk
WORKDIR /src
COPY sdk/package.json sdk/package-lock.json ./
RUN npm ci --ignore-scripts
COPY sdk ./
RUN npm run build

FROM golang:1.27.5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY web/*.go ./web/
COPY --from=web /src/dist ./web/dist
COPY sdk/*.go ./sdk/
COPY --from=sdk /src/dist ./sdk/dist
RUN CGO_ENABLED=0 go build -trimpath -o /out/ ./cmd/server ./cmd/bench

FROM gcr.io/distroless/static-debian13:nonroot AS bench
COPY --from=build /out/bench /bench
ENTRYPOINT ["/bench"]

FROM gcr.io/distroless/static-debian13:nonroot AS server
COPY --from=build /out/server /server
ENTRYPOINT ["/server"]
