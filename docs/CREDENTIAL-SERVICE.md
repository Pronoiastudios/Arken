# Linux credential service

In this mode Arken connects to a Unix socket. A system service adds the OpenRouter key and sends requests to OpenRouter over HTTPS. Arken can stream chat, read the model catalogue, and recover generation costs through that connection. Each service request uses one of those three routes.

The system service uses a separate Linux identity. Its executable and configuration belong to root. The key lives in a root-only file under `/etc/arken-key`; systemd gives the service a private copy at startup. The socket belongs to the desktop user who installs it. Other programs running as that user can spend credit through the socket. An administrator can read or replace the key.

## Installation

Build both binaries as your ordinary user in the reviewed checkout. Run only the installation step with administrator privileges. Install from a trusted checkout while other agents with write access to it are idle.

```sh
go build -trimpath -buildvcs=false -o arken .
go build -trimpath -buildvcs=false -o packaging/key-service/arken-key-service ./cmd/arken-key-service
sudo ./packaging/key-service/install.py
```

The installer asks for a fresh OpenRouter key with typing hidden. It installs the helper, enables its socket at boot, and uses systemd to start the helper on demand. Re-running the installer updates the helper and retains the stored key. Updates and rotation may interrupt requests already using the service.

Use `./arken --paths` to locate the active configuration. Remove the old `api_key` entry, unset `OPENROUTER_API_KEY` in the launch environment, and add this at the top level of the TOML file, before any table headers:

```toml
credential_socket = "/run/arken-key/provider.sock"
```

Launch the newly built Arken. After confirming a request works, revoke the old key to retire copies in historical files. Remove old environment exports from any launcher or shell startup files.

## Rotate the key

```sh
sudo ./packaging/key-service/install.py --rotate
```

The installer prompts for the replacement and reloads a running helper. Once a request succeeds, revoke the previous key. In service mode, Arken's `:key` command directs you here.

## Check the service

```sh
systemctl status arken-key.socket arken-key.service
```

Before first use, the socket can be listening while the service is idle. A missing socket or an unavailable service produces a connection error. Arken requires the selected service for provider requests.
