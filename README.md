# gomjpeg

`gomjpeg` is a small Go HTTP server that converts images into an MJPEG stream for
clients such as VLC. It recursively discovers JPEG, PNG, GIF, and WebP images
and presents them in either shuffled slideshow or live-follow mode.

## Requirements

- Go 1.26.8 or newer

## Install and build

Run the source directly:

```sh
go run . slideshow ./slides
```

Or build a standalone executable:

```sh
go build -o gomjpeg .
```

## Modes

### Slideshow

Randomly cycles through all supported images under a directory:

```sh
gomjpeg slideshow ./slides
```

The image list is reshuffled after each complete cycle. Send `SIGHUP` to reload
and reshuffle the list immediately:

```sh
kill -HUP <pid>
```

### Follow

Displays the newest existing image, then monitors the directory recursively for
new images:

```sh
gomjpeg follow ./slides
```

New images replace the current frame immediately and are queued for display
only in follow mode. Queued images appear for the configured interval; if no
images are queued after a newly arrived image's interval, the frame is cleared.
The newest image found at startup remains visible until a new image arrives.

## Options

Every option can be used with both commands:

```text
-dir string        Base directory to scan recursively (default "./slides")
-width int         Output width in pixels (default 1280)
-height int        Output height in pixels (default 720)
-interval duration Duration to show each image (default 5s)
-quality int       JPEG quality from 1 to 100 (default 85)
-addr string       HTTP listen address (default ":8080")
```

Example:

```sh
gomjpeg slideshow ./photos -width 1920 -height 1080 -interval 10s -quality 90 -addr :8090
```

A directory can also be passed as the final positional argument:

```sh
gomjpeg follow ./photos
```

## Viewing the stream

Start the server, then open this URL in VLC:

```text
http://localhost:8080/stream.mjpeg
```

If `-addr` uses another host or port, update the URL accordingly.

## Supported images

The following file extensions are detected case-insensitively:

- `.jpg`
- `.jpeg`
- `.png`
- `.gif`
- `.webp`

Images are resized to fit the configured width and height while preserving their
aspect ratio. The resulting frame is letterboxed on a black background and
encoded as JPEG.
