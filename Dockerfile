# The build stage runs on the build machine and cross-compiles; only the last stage is per platform.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH
ENV CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH
RUN apk --no-cache add git make
WORKDIR /src
COPY . .
RUN make

FROM alpine
COPY --from=build /src/bin/gonsul /usr/bin/gonsul
RUN adduser -D gonsul
USER gonsul

ENTRYPOINT [ "/usr/bin/gonsul" ]
