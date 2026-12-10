FROM golang:1.27-alpine AS build
ENV CGO_ENABLED=0
RUN apk --no-cache add git make
WORKDIR /src
COPY . .
RUN make

FROM alpine
COPY --from=build /src/bin/gonsul /usr/bin/gonsul
RUN adduser -D gonsul
USER gonsul

ENTRYPOINT [ "/usr/bin/gonsul" ]
