## Account Creation

```mermaid
flowchart TD

User[User]
App[Website / Mobile App]
AccountService[Account Service]
CloudDB[(Cloud Database)]

User -->|Create Account| App
App -->|API Call| AccountService
AccountService -->|Store User| CloudDB
AccountService -->|Response| App
```

## Organization Creation

```mermaid
flowchart TD

User[User]
App[Website / Mobile App]
AccountService[Account Service]
CloudDB[(Cloud Database)]

User -->|Create Organization| App
App -->|Create Org API| AccountService
AccountService -->|Store Organization| CloudDB
AccountService -->|Response| App
```

## Desktop Attach

```mermaid
flowchart TD

User[User]
DeskconnCLI[desk-cli]
AccountService[Account Service]
CloudDB[(Cloud Database)]
CloudRouter[cloud-router]
Deskconnd[deskconn daemon]

User -->|Run attach command| DeskconnCLI

DeskconnCLI -->|Send Credentials| AccountService
AccountService -->|Validate User| CloudDB

DeskconnCLI -->|Provide / Check Organization| AccountService
AccountService -->|Create Org if needed| CloudDB

DeskconnCLI -->|Attach Desktop| AccountService
AccountService -->|Store Desktop Info| CloudDB

AccountService -->|Start REALM| CloudRouter

CloudRouter -->|Notify Desktop| Deskconnd

Deskconnd -->|Register Procedures| CloudRouter
```

## Persistent connection

```mermaid
sequenceDiagram
    participant C as desk-cli
    participant D as deskconn daemon
    participant Dev as Device

    C->>D: Call procedure (targetDeviceID)

    D->>D: Check if session exists for targetDeviceID

    alt Session exists
        D->>D: Reuse existing session
    else Session does not exist
        D->>Dev: Create new session
        Dev-->>D: Session established
        D->>D: Store session for future use
    end

    D->>Dev: Forward procedure call using session
    Dev-->>D: Response
    D-->>C: Return response
```

### Raw streams

Shell, exec, logs, port forwarding, agent forwarding and file transfer don't use procedure calls: they
run on raw streams opened alongside the session (QUIC streams, or WebRTC data channels once XConn
has a direct path to the device). The CLI opens those on the same persistent connection, through the
daemon's stream proxy on its socket (`~/.deskconn/deskconn.sock`), and never connects to a machine of
the account itself: the daemon's connection decides whether a stream goes routed or direct. Without the
daemon, the CLI fails and says how to start it. Only a standalone machine is reached on a routed
connection of the CLI's own while the daemon isn't running, by every command but `desk top`.

```mermaid
sequenceDiagram
    participant C as desk-cli
    participant D as deskconn daemon
    participant Dev as Device

    C->>D: Which transport? (targetDeviceID)
    D->>D: Reuse or create the session, as above
    D-->>C: quic | webrtc

    C->>D: Open stream (targetDeviceID, transport, label)
    D->>Dev: Open QUIC stream / data channel on the session's connection
    D-->>C: OK

    C->>Dev: Key exchange, then encrypted traffic (the daemon only relays it)
```

The two transports speak different protocols per feature, so the daemon can't translate between them:
the CLI asks which one the connection has and uses that one for the whole operation. The key exchange
is end to end between the CLI and the device, so the daemon relays ciphertext only.
