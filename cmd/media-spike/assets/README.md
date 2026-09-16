# Generated media-spike assets

The desktop build task stages compiled Angular assets and third-party notices here.
They are ignored by version control. This placeholder permits source discovery, but
startup fails explicitly unless the compiled `index.html` is present.

From `backend/`, with native prerequisites installed:

```sh
go tool wails3 task -taskfile Taskfile.desktop.yml build
```
