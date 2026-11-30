# Web Server

Open a project in Pencode and click **Web Server** in the status bar to serve
the project's files over HTTP. The button shows **Listening..** during startup
and the assigned port in green with a leading colon once the listener is ready.
The workspace host opens the full URL in its default browser. The full URL is
also available in the button's tooltip. Click the port to stop the server.

Each project gets its own server on an automatically assigned port on
`127.0.0.1` of the workspace host. Closing the project or disabling the
extension stops its server.
