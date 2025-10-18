# Title: Initial Working Implementation of mcp-swap

## Overview

This plan establishes a working baseline implementation of mcp-swap, a Tailscale-based HTTP server that dynamically manages and proxies requests to MCP (Model Context Protocol) servers. The primary goals are to:

1. Fix the test infrastructure and make it fully functional
2. Align the configuration system with config.example.yaml as the canonical specification
3. Implement a plug.Manager system to handle per-user plug lifecycle management
4. Create a fully functional main server with proper routing, authentication, and cleanup

This plan prioritizes getting the core functionality working end-to-end while maintaining code quality through tests and static analysis.

## Design Requirements

### 1. Configuration System (internal/config)

**Current State Issues:**
- Config struct defines `Plugs` as a slice `[]*PlugConfig`, but config.example.yaml uses a dictionary/map structure with string keys
- Missing top-level fields: `hostname`, `dir`, `log`, `ttl`
- PlugConfig missing `ttl` field
- No YAML parsing implementation (functions return nil)
- No tests exist for configuration loading

**Requirements:**
- Update Config struct to match config.example.yaml structure:
  ```go
  type Config struct {
      Hostname string                 `yaml:"hostname"`  // default: "mcpswap"
      Dir      string                 `yaml:"dir"`       // default: "data"
      Log      string                 `yaml:"log"`       // default: "info"
      TTL      int                    `yaml:"ttl"`       // default: 0 (no timeout)
      Plugs    map[string]*PlugConfig `yaml:"plugs"`     // map with string keys
  }
  ```
- Update PlugConfig struct:
  ```go
  type PlugConfig struct {
      ID          string `yaml:"-"`           // populated from map key
      Cmd         string `yaml:"cmd"`         // required
      TTL         int    `yaml:"ttl"`         // default: -1 (use global)
      Name        string `yaml:"name"`        // optional
      Description string `yaml:"description"` // optional
  }
  ```
- Implement LoadFromPath:
  - Open file and handle errors
  - Delegate to LoadFromReader
- Implement LoadFromReader:
  - Parse YAML using gopkg.in/yaml.v3
  - Apply default values for optional fields
  - Populate PlugConfig.ID from map keys
  - Parse and remove comments from Cmd field (supports `|` style with inline comments)
  - Resolve TTL values: For each PlugConfig, if TTL == -1 (unset in YAML), set it to Config.TTL (global default)
  - After resolution, all PlugConfig.TTL values are >= 0 (resolved, ready to use)
  - Validate required fields (Cmd must be present)
  - Return descriptive errors for invalid configuration
- Command parsing: Strip inline comments from multi-line commands preserving the executable command

**Default Values:**
- `hostname`: "mcpswap"
- `dir`: "data"
- `log`: "info"
- `ttl`: 0 (no timeout)
- `PlugConfig.ttl`: -1 (in YAML; means "use global Config.TTL"; resolved during load)

### 2. Test Infrastructure Fixes

**Current State Issues:**
- Tests fail because they reference `internal/build/wrongsum` but binary is built to `build/wrongsum`
- No configuration tests exist

**Requirements:**
- Fix plug_test.go to use correct path: `../../build/wrongsum`
- Create config_test.go with comprehensive tests:
  - Test LoadFromReader with valid config
  - Test default value application
  - Test Cmd comment stripping
  - Test TTL resolution (PlugConfig.TTL -1 → Config.TTL)
  - Test error handling (missing required fields, invalid YAML)
  - Test map-to-ID population
- Ensure `make test` runs successfully with all tests passing
- Verify staticcheck passes without errors

### 3. plug.Plug State and TTL Management

**Purpose:**
Make plug.Plug self-managing with internal state tracking and TTL lifecycle. This simplifies the Manager and makes Plug more robust and concurrency-safe.

**Requirements for plug.Plug enhancements:**
- Add state management to plug.Plug:
  ```go
  type PlugState int

  const (
      PlugStateStopped PlugState = iota  // initial state
      PlugStateStarting                  // Connect() called, process starting
      PlugStateReady                     // process running and ready
      PlugStateStopping                  // Close() called, shutting down
  )
  ```
- Update Plug struct in `internal/plug/plug.go`:
  ```go
  type Plug struct {
      l     sync.RWMutex              // protects all fields
      state PlugState

      // Config metadata (immutable after creation)
      ID          string
      Name        string
      Description string

      cmdArgs []string                 // parsed from PlugConfig.Cmd
      env     []string

      cmd *exec.Cmd

      stdin  io.WriteCloser
      stdout io.ReadCloser

      stopContext context.CancelFunc

      // Message routing for JSON-RPC
      pendingRequests map[any]chan []byte
      requestsMu      sync.Mutex

      // TTL management
      ttlDuration time.Duration       // from cfg.TTL (resolved at config load time)
      ttlTimer    *time.Timer         // nil when no TTL active
  }
  ```
- Update `New()` constructor:
  ```go
  func New(cfg *config.PlugConfig) *Plug
  ```
  - Accept only PlugConfig parameter
  - Populate ID, Name, Description from cfg
  - Store cfg.TTL as ttlDuration (already resolved at config load time)
  - Parse cfg.Cmd into cmdArgs internally using SanitizeCommand helper:
    - Use shlex library for proper shell command parsing
    - Strip comment lines (lines starting with #)
    - Handle line continuations with backslash
    - Use shlex.Windows.Split on Windows, shlex.Posix.Split on Unix
    - Return error if command is empty after parsing
    - Helper function signature: `SanitizeCommand(cmdStr string) ([]string, error)`
  - Initialize state to PlugStateStopped
  - Config fields are immutable after creation
  - No stderrLogger parameter - handled internally
- Update `Connect(ctx context.Context) error`:
  - Transition state: Stopped -> Starting
  - If already Ready, return nil (idempotent - already connected)
  - If Starting, return error "plug is already starting"
  - If Stopping, return error "plug is stopping"
  - Start the process
  - Set up stderr pipe and start goroutine to log stderr lines to slog.Info:
    ```go
    go func() {
        scanner := bufio.NewScanner(stderr)
        for scanner.Scan() {
            slog.Info(fmt.Sprintf("mcp[%s]: %s", p.ID, scanner.Text()))
        }
    }()
    ```
  - Transition state: Starting -> Ready
  - Start TTL timer if ttlDuration > 0
  - All state transitions must be concurrency-safe
  - Note: Connect() is NOT safe to call concurrently - caller must serialize calls
- Add `ResetTTL()` method:
  - Reset the TTL timer to extend idle timeout
  - Only reset if state is Ready
  - Thread-safe with mutex
  - If no TTL configured, this is a no-op
- Update `Close()` method:
  - Transition state to Stopping
  - If already Stopping or Stopped, return (idempotent)
  - Cancel TTL timer if active
  - Stop the process (existing logic)
  - Transition state to Stopped
  - Thread-safe with mutex
- Add `State() PlugState` method:
  - Return current state
  - Thread-safe (read lock)
- Add `IsReady() bool` method:
  - Return true if state == PlugStateReady
  - Thread-safe (read lock)
- Update `ServeHTTP()`:
  - Check state before processing
  - Return 503 if not Ready
  - Call ResetTTL() after successful request processing
- TTL Timer Implementation:
  - When timer expires, call Close() on self
  - Timer should be cancellable on Close()
  - Timer reset should cancel old timer and create new one

### 4. plug.Manager - Per-User Plug Lifecycle Management

**Purpose:**
Each authenticated user gets their own Manager instance that handles multiple plug.Plug instances for that user. Manager implements http.Handler to route requests to the appropriate Plug, automatically starting plugs on demand.

**Architecture:**
- Manager is an http.Handler
- Manager manages multiple plug.Plug instances (one per MCP server)
- Each plug.Plug is also an http.Handler (communicates with MCP server process)
- Manager routes HTTP requests to the correct Plug based on path

**Requirements:**
- Create new file: `internal/plug/manager.go`
- Manager struct:
  ```go
  type Manager struct {
      config   *config.Config
      plugs    map[string]*Plug     // plugId -> Plug instance (never removed, minimal resources)
      mu       sync.RWMutex
      userID   string               // Tailscale user ID
  }
  ```
- Constructor: `NewManager(cfg *config.Config, userID string) *Manager`
  - Initialize plugs map
  - Store config and userID
- **Implement http.Handler interface:**
  - `ServeHTTP(w http.ResponseWriter, r *http.Request)`:
    - Extract plugId from request context (Server adds it before calling Manager)
    - If no plugId in context, return 400 Bad Request
    - Call getOrStart(r.Context(), plugId) to get Plug (auto-starts if needed)
    - If error from getOrStart, return 503 Service Unavailable
    - Delegate to plug.ServeHTTP (Plug handles JSON-RPC and TTL reset)
- Private methods:
  - `getOrStart(ctx context.Context, plugId string) (*Plug, error)`:
    - Check if plug exists in map
    - If exists and IsReady(), return it
    - If exists but not ready (Starting/Stopping), return error "plug not ready"
    - If doesn't exist:
      - Look up PlugConfig by plugId (return error if not found)
      - Create new Plug: `plug.New(plugConfig)`
      - Plug parses Cmd, uses cfg.TTL, handles stderr logging all internally
      - No TTL callback needed (plug handles its own shutdown)
      - Call plug.Connect(ctx)
      - Store in plugs map (never removed, minimal resources)
    - Thread-safe with mutex
- Public methods:
  - `Stop(plugId string) error`:
    - Look up plug (return error if not found)
    - Call plug.Close()
    - Keep plug in map (don't remove)
    - Thread-safe with mutex
  - `StopAll() error`:
    - Iterate all plugs and call Close() in parallel
    - Use errgroup for error collection
    - Don't clear plugs map
    - Thread-safe with mutex
  - `List() []*Plug`:
    - Return slice of all Plug instances from config (in config order)
    - For each plugId in config:
      - If plug exists in map, include it
      - If plug doesn't exist yet:
        - Create Plug instance (Stopped state): `plug.New(plugConfig)`
        - Plug parses Cmd, uses cfg.TTL, handles stderr logging internally
        - Add to map
    - This ensures all configured plugs have instances available for display
    - Caller can access plug.ID, plug.Name, plug.Description for display
    - Caller can check plug.IsReady() to determine running state
    - Thread-safe with mutex for creating new plugs

### 5. plug.Server - Multi-User HTTP Handler

**Purpose:**
Server encapsulates all multi-user, multi-plug functionality and implements http.Handler. It manages the registry of per-user Manager instances and handles routing, authentication context, and graceful shutdown. This abstracts all complexity away from the main binary.

**Architecture:**
- Server is an http.Handler
- Server manages multiple plug.Manager instances (one per user)
- Each plug.Manager is also an http.Handler (manages plugs for one user)
- Server routes HTTP requests to the correct Manager based on User in context
- User information flows through context, not as parameters

**Requirements:**
- Create new file: `internal/plug/server.go`
- Define User struct:
  ```go
  type User struct {
      ID   string  // Tailscale user ID (unique identifier)
      Name string  // Display name (optional)
      // Add other identity fields as needed
  }
  ```
- Define context key for User:
  ```go
  type contextKey struct{}
  var UserContextKey = contextKey{}
  ```
- Server struct:
  ```go
  type Server struct {
      config   *config.Config
      managers map[string]*Manager  // User.ID -> Manager
      mu       sync.RWMutex
  }
  ```
- Constructor: `NewServer(cfg *config.Config) *Server`
  - Initialize managers map
  - Store config
- **Implement http.Handler interface:**
  - `ServeHTTP(w http.ResponseWriter, r *http.Request)`:
    - Extract User from request context (injected by auth middleware outside Server)
    - If no User in context, return 403 Forbidden
    - Route based on path and method (manual parsing with strings.TrimPrefix):
      - `GET /`: call handleList(w, r)
      - `POST /m/{plugId}`: extract plugId from path, call handleProxy(plugId, w, r)
      - `DELETE /m/{plugId}`: extract plugId from path, call handleStop(plugId, w, r)
      - `GET /m/{plugId}`: return 405 Method Not Allowed
      - Everything else: return 404 Not Found
    - Path parsing: use strings.TrimPrefix("/m/", path) to extract plugId
    - Validate plugId is not empty after extraction
- Private methods:
  - `getOrCreateManager(r *http.Request) *Manager`:
    - Extract User from request context
    - Check if manager exists for User.ID
    - If not, create new Manager: `NewManager(s.config, user.ID)`
    - Store in managers map
    - Thread-safe with mutex
    - Manager creates Plugs, which handle stderr logging internally
  - `handleList(w http.ResponseWriter, r *http.Request)`:
    - Get or create Manager for user (via getOrCreateManager)
    - Call manager.List() to get []*Plug
    - Render HTML page with plug list
    - Each plug shows: name (or ID), description, status (via plug.IsReady())
    - Format as simple, clean HTML with proper escaping
  - `handleProxy(plugId string, w http.ResponseWriter, r *http.Request)`:
    - Get or create Manager for user (via getOrCreateManager)
    - Add plugId to request context
    - Delegate to manager.ServeHTTP (Manager extracts User and plugId from context)
  - `handleStop(plugId string, w http.ResponseWriter, r *http.Request)`:
    - Extract User from context
    - Get Manager for User.ID (don't create if doesn't exist)
    - If no manager, return 404 Not Found
    - Call manager.Stop(plugId)
    - If error, return 404 or 500 as appropriate
    - Return 204 No Content on success
- Public methods:
  - `Shutdown(ctx context.Context) error`:
    - Iterate all managers and call StopAll() in parallel
    - Use errgroup for error collection
    - Respect context timeout
    - Log errors but don't block shutdown
    - Thread-safe with mutex
- Helper functions (exported for use by auth middleware):
  - `func UserFromContext(ctx context.Context) (*User, bool)`: Extract User from context
  - `func ContextWithUser(ctx context.Context, user *User) context.Context`: Add User to context

### 6. Main Server Implementation (cmd/mcp-swap/mcp-swap.go)

**Current State:**
- Only prints a message, no actual functionality

**Purpose:**
The main binary is now extremely simple - it just sets up tsnet, creates a plug.Server, wraps it with auth middleware, and handles shutdown. All business logic is in the plug package.

**Requirements:**
- Parse flags (already defined)
- Load configuration:
  ```go
  cfg, err := config.LoadFromPath(*flagConfigPath)
  ```
- Set up logging based on config.Log level
- Create plug.Server:
  ```go
  plugServer := plug.NewServer(cfg)
  ```
- Create tsnet.Server:
  ```go
  ts := &tsnet.Server{
      Hostname: cfg.Hostname,
      Dir:      cfg.Dir,
  }
  ```
- Configure debug logging if `*flagDebugTSNet` is true (see mcp-plug.go example)
- Start tsnet and listen on TLS :443
- Create authentication middleware:
  - Wraps plugServer.ServeHTTP
  - Extract LocalClient from tsnet.Server
  - Call WhoIs on request RemoteAddr
  - If Whois fails, return 403 Forbidden (don't call next handler)
  - Extract userID from UserProfile
  - Add userID to request context
  - Call plugServer.ServeHTTP(w, r.WithContext(ctx))
- Optional: wrap with debug middleware if `*flagDebugAllRequests`
- Signal handling for graceful shutdown:
  - Listen for SIGINT/SIGTERM
  - On signal:
    - Stop accepting new connections
    - Create context with timeout (e.g., 10 seconds)
    - Call plugServer.Shutdown(ctx)
    - Log any errors but don't block shutdown
    - Exit cleanly
- **That's it!** All routing, manager registry, plug lifecycle is handled by plug.Server

**Architecture Summary:**
```
main()
  → tsnet.Server
  → auth middleware (adds userID to context)
  → plug.Server (http.Handler)
      → plug.Manager (http.Handler, one per user)
          → plug.Plug (http.Handler, one per MCP server)
              → MCP server process (stdio)
```

### 7. Per-User Isolation

**Requirements:**
- Each Tailscale user gets their own Manager instance
- Managers are created lazily on first request
- User cannot access another user's plugs
- User cannot see if another user has plugs running
- Managers maintain independent state (running plugs)
- Plugs manage their own TTL timers
- All isolation logic handled by plug.Server

### 8. HTML Template for GET /

**Requirements:**
- Simple, clean HTML (no JavaScript required)
- Use `html/template` package from Go standard library
- Define template as inline string constant in server.go
- Show list of available plugs from config
- Each plug entry shows:
  - Name (bold) or ID if name not set
  - Description (if available)
  - Status indicator: "Running" or "Stopped" (use gray text for stopped)
  - No action buttons (use HTTP clients for POST/DELETE)
- Template structure:
  ```html
  <!DOCTYPE html>
  <html>
  <head><title>MCP Swap - Available Plugs</title></head>
  <body>
    <h1>Available MCP Servers</h1>
    <ul>
      {{range .Plugs}}
      <li>
        <strong>{{.Name}}</strong>
        <span style="color: gray">[{{.Status}}]</span>
        {{if .Description}}<br>{{.Description}}{{end}}
      </li>
      {{end}}
    </ul>
  </body>
  </html>
  ```
- Proper HTML escaping for user-provided content (automatic with html/template)
- Responsive and readable on terminal browsers

## Testing Plan

### Unit Tests

1. **config package** (config_test.go):
   - TestLoadFromReader_ValidConfig
   - TestLoadFromReader_DefaultValues
   - TestLoadFromReader_CmdCommentStripping
   - TestLoadFromReader_MissingRequired
   - TestLoadFromReader_InvalidYAML
   - TestLoadFromPath_FileNotFound
   - TestLoadFromPath_ValidFile

2. **plug package** (existing tests + new):
   - Fix TestPlugMCPFlow (path correction)
   - Fix TestPlugConcurrentRequests (path correction)
   - TestPlug_StateTransitions (new)
   - TestPlug_TTL (new)
   - TestPlug_TTLReset (new)
   - TestPlug_ConcurrentAccess (new)
   - TestPlug_CommandParsing (new)
   - TestManager_ServeHTTP (new)
   - TestManager_Stop (new)
   - TestManager_StopAll (new)
   - TestManager_List (new)

### Integration Tests

1. **Multi-user plug.Server integration test** (automated):
   - Create integration test file: `internal/plug/server_integration_test.go`
   - **Tests plug.Server directly** - the complete multi-user, multi-plug system
   - Test setup:
     - Create test config with multiple MCP servers (wrongsum, timemcp, envmcp)
     - Set short TTL values (500ms or 1 second) for fast, reliable testing
     - Create plug.Server instance: `server := plug.NewServer(cfg)`
     - Start httptest.Server wrapping plug.Server
     - Create helper function to add userID to request context
     - All interactions via HTTP only (GET, POST, DELETE)
     - MCP server stderr automatically logged via slog.Info by Plug

   - **Test: Multi-user isolation**
     - User A GET / → verify sees all plugs (wrongsum, timemcp, envmcp) in stopped state
     - User A POST /m/wrongsum initialize → verify 200 OK
     - User A POST /m/wrongsum method call → verify correct response
     - User B GET / simultaneously → verify sees all plugs, wrongsum shows stopped (User B's view)
     - User B POST /m/wrongsum initialize → verify 200 OK (separate instance from User A)
     - Verify User A can still call wrongsum (independent instances)
     - User A DELETE /m/wrongsum → verify 204 No Content
     - User B POST /m/wrongsum method call → verify still works (User B instance unaffected)

   - **Test: Multiple plugs per user**
     - User A POST /m/wrongsum initialize + call
     - User A POST /m/timemcp initialize + call
     - User A POST /m/envmcp initialize + call
     - User A GET / → verify all three show ready state
     - User A DELETE /m/timemcp → verify only timemcp stopped
     - User A POST /m/wrongsum and /m/envmcp → verify still work

   - **Test: Concurrent requests (thread safety)**
     - Use errgroup to send 10 concurrent requests from User A to wrongsum
     - Verify all return valid responses
     - Verify no race conditions (use -race flag)
     - Send concurrent requests from different users to same plug type
     - Verify isolation maintained

   - **Test: TTL expiration and restart**
     - User A POST /m/wrongsum initialize + call
     - Wait for TTL to expire (test TTL + 100ms margin)
     - User A POST /m/wrongsum method call → verify auto-restarts (new process)
     - Verify needs re-initialization (state is fresh)

   - **Test: Invalid requests**
     - POST /m/nonexistent → verify 404 Not Found
     - GET /m/wrongsum → verify 405 Method Not Allowed
     - POST /invalid-path → verify 404 Not Found
     - Request without userID in context → verify 403 Forbidden

   - **Test: Graceful shutdown**
     - Start multiple plugs for multiple users
     - Call server.Shutdown(ctx)
     - Verify all plugs stopped gracefully
     - Verify managers cleaned up

   - **Test: HTML listing**
     - User A start wrongsum and timemcp
     - User A GET / → parse HTML response
     - Verify wrongsum shows "Running" or ready indicator
     - Verify timemcp shows "Running" or ready indicator
     - Verify envmcp shows "Stopped" or stopped indicator
     - Verify names, descriptions present and escaped properly

   - All assertions:
     - Per-user isolation (verified via independent state)
     - Concurrent access safety (verified with -race flag)
     - Proper JSON-RPC request/response handling
     - TTL behavior (expiration and restart)
     - Plug state transitions (stopped → starting → ready → stopped)
     - Manager auto-creation per user
     - Plug auto-start on first request
     - HTTP routing correctness
     - Graceful shutdown

2. **plug.Server unit tests** (in server_test.go):
   - Test ServeHTTP routing logic
   - Test getOrCreateManager (verify lazy creation)
   - Test handleList (verify HTML generation)
   - Test handleProxy (verify delegation to Manager)
   - Test handleStop (verify calls Manager.Stop)
   - Test Shutdown (verify calls all Manager.StopAll)

3. **End-to-end flow** (manual/scripted):
   - Start mcp-swap with test config
   - Authenticate via Tailscale (real tsnet)
   - GET / and verify plug list
   - POST /m/ddg with JSON-RPC initialize request
   - Verify plug starts
   - POST /m/ddg with JSON-RPC method call
   - Verify response
   - DELETE /m/ddg
   - Verify plug stops
   - Verify TTL stops plug after timeout

### Static Analysis
- Run `staticcheck ./...` with zero errors
- Ensure all exported functions have documentation comments

## Checklist

### Configuration System
- [ ] Update Config struct with hostname, dir, log, ttl, map-based Plugs
- [ ] Update PlugConfig struct with ttl field
- [ ] Implement LoadFromPath function
- [ ] Implement LoadFromReader function with YAML parsing
- [ ] Implement default value logic
- [ ] Implement Cmd comment stripping
- [ ] Implement TTL resolution (PlugConfig.TTL == -1 → Config.TTL)
- [ ] After TTL resolution, all PlugConfig.TTL values are >= 0
- [ ] Add validation for required fields
- [ ] Create config_test.go
- [ ] Write test for valid config loading
- [ ] Write test for default values
- [ ] Write test for Cmd comment stripping
- [ ] Write test for TTL resolution (-1 → global TTL)
- [ ] Write test for missing required fields
- [ ] Write test for invalid YAML
- [ ] Write test for file not found

### Test Infrastructure
- [ ] Fix plug_test.go path to use ../../build/wrongsum
- [ ] Verify TestPlugMCPFlow passes
- [ ] Verify TestPlugConcurrentRequests passes
- [ ] Run `make test` successfully

### plug.Plug State and TTL Enhancement
- [ ] Add PlugState type and constants to plug.go
- [ ] Update Plug struct with ID, Name, Description fields (immutable)
- [ ] Update Plug struct with state, ttlDuration, ttlTimer fields
- [ ] Remove stderrLogger field from Plug struct
- [ ] Update New() constructor signature: New(cfg *config.PlugConfig)
- [ ] Implement SanitizeCommand helper in plug.go using shlex library
  - [ ] Strip comment lines (starting with #)
  - [ ] Handle line continuations with backslash
  - [ ] Use shlex.Windows.Split on Windows, shlex.Posix.Split on Unix
  - [ ] Return error if command is empty
- [ ] In New(), parse cfg.Cmd into cmdArgs using SanitizeCommand
- [ ] In New(), populate ID, Name, Description from cfg
- [ ] In New(), store cfg.TTL as ttlDuration (already resolved)
- [ ] Initialize state to PlugStateStopped in New()
- [ ] Update Connect() to manage state transitions (Stopped->Starting->Ready)
- [ ] Update Connect() to set up stderr pipe and log to slog.Info internally
- [ ] Implement idempotent Connect() behavior
- [ ] Start TTL timer in Connect() if ttlDuration > 0
- [ ] Implement ResetTTL() method
- [ ] Update Close() to transition to Stopping then Stopped
- [ ] Update Close() to cancel TTL timer
- [ ] Implement idempotent Close() behavior
- [ ] Add State() method (thread-safe)
- [ ] Add IsReady() method (thread-safe)
- [ ] Update ServeHTTP() to check state and call ResetTTL()
- [ ] Implement TTL timer expiration logic (calls Close on self)
- [ ] Add tests for state transitions
- [ ] Add tests for TTL expiration
- [ ] Add tests for TTL reset
- [ ] Add tests for concurrent access
- [ ] Add test for stderr logging to slog.Info
- [ ] Add test for SanitizeCommand helper (comments, backslash continuation, shlex parsing)

### plug.Manager Implementation
- [ ] Create internal/plug/manager.go
- [ ] Define Manager struct (no timers, plugs never removed from map)
- [ ] Implement NewManager constructor
- [ ] Implement ServeHTTP method (http.Handler interface)
- [ ] Implement getOrStart private method (no TTL calculation needed)
- [ ] In getOrStart, call plug.New(plugConfig) - Plug handles everything
- [ ] Implement Stop method (stops plug, keeps in map)
- [ ] Implement StopAll method (stops all, keeps in map)
- [ ] Implement List method (returns []*Plug)
- [ ] In List, call plug.New(plugConfig) for missing plugs
- [ ] Create manager_test.go
- [ ] Write test for ServeHTTP with auto-start
- [ ] Write test for Stop
- [ ] Write test for StopAll
- [ ] Write test for List

### plug.Server Implementation
- [ ] Create internal/plug/server.go
- [ ] Define Server struct (manages per-user Managers)
- [ ] Implement NewServer constructor
- [ ] Implement ServeHTTP method (http.Handler interface)
- [ ] Implement route handling with manual path parsing (strings.TrimPrefix)
  - [ ] GET / → handleList
  - [ ] POST /m/{plugId} → extract plugId, call handleProxy
  - [ ] DELETE /m/{plugId} → extract plugId, call handleStop
  - [ ] GET /m/{plugId} → return 405
  - [ ] Everything else → return 404
- [ ] Implement getOrCreateManager private method
- [ ] Define HTML template as inline string constant using html/template
- [ ] Implement handleList private method (renders HTML with template)
- [ ] Implement handleProxy private method (delegates to Manager)
- [ ] Implement handleStop private method (calls Manager.Stop)
- [ ] Implement Shutdown method (stops all Managers)
- [ ] Create server_test.go
- [ ] Write test for ServeHTTP routing
- [ ] Write test for multi-user manager creation
- [ ] Write test for Shutdown

### Main Server Implementation
- [ ] Implement config loading in main()
- [ ] Set up logging based on config
- [ ] Create plug.Server instance
- [ ] Create and configure tsnet.Server
- [ ] Start tsnet and listen on TLS
- [ ] Implement Tailscale Whois authentication middleware
- [ ] Wire up plug.Server with auth middleware
- [ ] Wire up debug middleware if enabled
- [ ] Implement signal handling for SIGINT/SIGTERM
- [ ] Implement graceful shutdown (call plugServer.Shutdown)

### plug.Server Integration Testing
- [ ] Create internal/plug/server_integration_test.go
- [ ] Set up test with plug.Server, httptest.Server, and test config
- [ ] Implement helper to inject userID into request context
- [ ] Test: Multi-user isolation
  - [ ] User A and B access same plug type independently
  - [ ] User A DELETE doesn't affect User B
  - [ ] Verify separate instances per user
- [ ] Test: Multiple plugs per user
  - [ ] User A starts wrongsum, timemcp, envmcp
  - [ ] Verify GET / shows correct states
  - [ ] Delete one plug, others unaffected
- [ ] Test: Concurrent requests (with -race flag)
  - [ ] 10 concurrent requests from User A to wrongsum
  - [ ] Concurrent requests from different users
  - [ ] Verify no race conditions
- [ ] Test: TTL expiration and restart
  - [ ] Start plug, wait for TTL expiration
  - [ ] Verify plug auto-restarts on next request
  - [ ] Verify state is fresh after restart
- [ ] Test: Invalid requests
  - [ ] POST /m/nonexistent returns 404
  - [ ] GET /m/wrongsum returns 405
  - [ ] No userID in context returns 403
- [ ] Test: Graceful shutdown
  - [ ] Start multiple plugs for multiple users
  - [ ] Call server.Shutdown(ctx)
  - [ ] Verify all stopped gracefully
- [ ] Test: HTML listing
  - [ ] Parse HTML response from GET /
  - [ ] Verify plug names, descriptions, states
  - [ ] Verify proper HTML escaping
- [ ] Manual end-to-end test with real Tailscale authentication

### Documentation and Polish
- [ ] Add godoc comments to all exported types and functions
- [ ] Run staticcheck and fix all issues
- [ ] Run `make test` and verify all tests pass
- [ ] Update README.md if needed with usage examples
- [ ] Test with config.example.yaml end-to-end
