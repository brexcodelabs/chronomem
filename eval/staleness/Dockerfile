# Contexto: a raiz do repositório. A base é a imagem oficial do ai-memory, para usar o cliente dele nos hooks.
FROM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /staleness ./eval/staleness

FROM akitaonrails/ai-memory@sha256:d9ab7c0534542f47e182e530642dad0b6331ade13da0d2f2d1db3420a314c767
COPY --from=build /staleness /usr/local/bin/staleness
COPY clients/directive.md /usr/local/share/chronomem/directive.md
ENTRYPOINT ["staleness"]
