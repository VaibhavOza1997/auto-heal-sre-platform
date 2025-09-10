FROM golang:1.22 AS build
WORKDIR /src
COPY . .
RUN go mod tidy && go build -o healer main.go

FROM gcr.io/distroless/base-debian12
COPY --from=build /src/healer /healer
EXPOSE 8080
ENTRYPOINT ["/healer"]
