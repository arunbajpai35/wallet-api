FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /wallet-api .

FROM alpine:3.23
RUN apk add --no-cache ca-certificates
COPY --from=build /wallet-api /usr/local/bin/wallet-api
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/wallet-api"]
