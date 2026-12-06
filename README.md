# Web Server

Open a project in Pencode and right-click **Web Server** in the status bar.
Check one or more IP addresses on the workspace host and select **Start Web
Server**. The first left-click also opens the address picker when the project
has no selection yet.

All selected addresses share one port. The status bar
shows the port and lists every URL in its tooltip. The workspace host opens one
URL in its default browser. Click the port to stop the server. Address changes
made while the server is running apply the next time it starts, and the project
keeps the selection until it closes. Closing the project or disabling the
extension also stops its server.

The extension settings choose a random port by default or a fixed port from
1 through 65535. Port setting changes apply the next time the server starts.
