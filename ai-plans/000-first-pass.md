# About

This is a first pass plan with claude to get the repo into a working state

- make `make test` work
- the current stub code that may be inconsistent with config.example.yaml
- update internal/config to be consistent with config.example.yaml
  - update tests to verify configuration and default values are correct
  - use config.example.yaml as the canonical truth about what options should be supported
- plug.Session - manages all available plug.Plug and their state for a user
  - each plug should be identified with a unique session id
  - the Session when starting a plug will always create a session id for it and key off of it
  - plugs are started on first request
  - the Web server will extract the session Id and place it into the http.Request Context
- create first working version of `cmd/mcp-swap/mcp-swap.go`
  - starts a tsnet.Server (use cmd/examples/mcp-plug/mcp-plug.go as example)
  - Endpoints:
    - `GET /` - lists the MCP servers available to the current user
    - `POST /m/:plug_id` - proxies the request to a plug. requires a session id unless it is an initialiation json rpc request.
    - `GET /m/:plug_id` - 405 method not allowed (not supported)
    - `DELETE /m/plug_id` - stops the plug, use the session id

## MCP Session Spec

An MCP "session" consists of logically related interactions between a client and a server, beginning with the initialization phase. To support servers which want to establish stateful sessions:

- A server using the Streamable HTTP transport MAY assign a session ID at initialization time, by including it in an `Mcp-Session-Id` header on the HTTP response containing the `InitializeResult`.
  - The session ID SHOULD be globally unique and cryptographically secure (e.g., a securely generated UUID, a JWT, or a cryptographic hash).
  - The session ID MUST only contain visible ASCII characters (ranging from 0x21 to 0x7E).
- If an `Mcp-Session-Id` is returned by the server during initialization, clients using the Streamable HTTP transport MUST include it in the `Mcp-Session-Id` header on all of their subsequent HTTP requests.
  - Servers that require a session ID SHOULD respond to requests without an `Mcp-Session-Id` header (other than initialization) with HTTP 400 Bad Request.
- The server MAY terminate the session at any time, after which it MUST respond to requests containing that session ID with HTTP 404 Not Found.
- When a client receives HTTP 404 in response to a request containing an `Mcp-Session-Id`, it MUST start a new session by sending a new `InitializeRequest` without a session ID attached.
- Clients that no longer need a particular session (e.g., because the user is leaving the client application) SHOULD send an HTTP DELETE to the MCP endpoint with the `Mcp-Session-Id` header, to explicitly terminate the session.
  - The server MAY respond to this request with HTTP 405 Method Not Allowed, indicating that the server does not allow clients to terminate sessions.
