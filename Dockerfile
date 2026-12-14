FROM docker.io/library/golang:1.27-alpine@sha256:cf6fca6641884b8433441b2b0652976f975e1d0fdd26d177eaaf8596087f3125 AS build-env

ENV CGO_ENABLED=0

RUN apk add --no-cache make git ncurses

# Build gopass
WORKDIR /home/runner/work/gopass/gopass

COPY go.mod .
COPY go.sum .
RUN go mod download

COPY . .

ARG goflags_arg=""
ENV GOFLAGS=$goflags_arg

RUN make clean
RUN make gopass

# Build gopass-jsonapi
# v1.17.8
ARG GOPASS_JSONAPI_REF=a1bfa8a484c785bbd064c0fb118ef26c17011b06
WORKDIR /home/runner/work/gopass/gopass-jsonapi
RUN git init && \
    git remote add origin https://github.com/gopasspw/gopass-jsonapi.git && \
    git fetch --depth 1 origin "${GOPASS_JSONAPI_REF}" && \
    git checkout --detach FETCH_HEAD && \
    go mod download && \
    make clean && \
    make gopass-jsonapi

# Build gopass-hibp
# v1.17.8
ARG GOPASS_HIBP_REF=6d0982c0df329560ec07fd862e29efe860494edf
WORKDIR /home/runner/work/gopass/gopass-hibp
RUN git init && \
    git remote add origin https://github.com/gopasspw/gopass-hibp.git && \
    git fetch --depth 1 origin "${GOPASS_HIBP_REF}" && \
    git checkout --detach FETCH_HEAD && \
    go mod download && \
    make clean && \
    make gopass-hibp

# Build gopass-summon-provider
# v1.17.8
ARG GOPASS_SUMMON_PROVIDER_REF=0a9c6bfa2e2f29c248a850c17e62478b33e601fb
WORKDIR /home/runner/work/gopass/gopass-summon-provider
RUN git init && \
    git remote add origin https://github.com/gopasspw/gopass-summon-provider.git && \
    git fetch --depth 1 origin "${GOPASS_SUMMON_PROVIDER_REF}" && \
    git checkout --detach FETCH_HEAD && \
    go mod download && \
    make clean && \
    make gopass-summon-provider

# Build git-credential-gopass
# v1.17.8
ARG GIT_CREDENTIAL_GOPASS_REF=6f3558d248f91b2d261b164f930e5c36ad9546d7
WORKDIR /home/runner/work/gopass/git-credential-gopass
RUN git init && \
    git remote add origin https://github.com/gopasspw/git-credential-gopass.git && \
    git fetch --depth 1 origin "${GIT_CREDENTIAL_GOPASS_REF}" && \
    git checkout --detach FETCH_HEAD && \
    go mod download && \
    make clean && \
    make git-credential-gopass

FROM docker.io/library/alpine@sha256:28bd5fe8b56d1bd048e5babf5b10710ebe0bae67db86916198a6eec434943f8b
RUN apk add --no-cache ca-certificates git gnupg && \
    addgroup -g 10001 -S gopass && \
    adduser -u 10001 -S -G gopass -h /home/gopass gopass
COPY --from=build-env /home/runner/work/gopass/gopass/gopass /usr/local/bin/
COPY --from=build-env /home/runner/work/gopass/gopass-jsonapi/gopass-jsonapi /usr/local/bin/
COPY --from=build-env /home/runner/work/gopass/gopass-hibp/gopass-hibp /usr/local/bin/
COPY --from=build-env /home/runner/work/gopass/gopass-summon-provider/gopass-summon-provider /usr/local/bin/
COPY --from=build-env /home/runner/work/gopass/git-credential-gopass/git-credential-gopass /usr/local/bin/
USER gopass
WORKDIR /home/gopass
