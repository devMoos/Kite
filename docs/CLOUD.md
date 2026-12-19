# Kite on a server

Kite can run on a server instead of your computer: agents work there, each in a machine of its own, and you reach the dashboard in a browser (or in the desktop app) after signing in. Nothing runs on your computer.

## What changes on a server

| | On your computer | On a server |
|---|---|---|
| Who gets in | the app's own key | an account: email and password (`kite users add`), or single sign-on |
| Where commands run | on your system, under OS isolation | in a container made for the session (`sandbox.isolation: container`) |
| Projects | your folders | folders under `server.workspace_roots`; the project picker makes one or clones a Git repository |
| Model keys | the vault | `KITE_<PROVIDER>_API_KEY` in the service's environment, or the vault |

## Accounts

```sh
kite users add you@example.com            # asks for a password (10+ characters); role admin
kite users add ann@example.com --role operator
kite users list
kite users password you@example.com
kite users remove ann@example.com
kite users invite ann@example.com --role operator --url https://kite.example.com   # a link Ann opens to create her account
kite users invite --role viewer           # a link for whoever opens it first
kite users reset ann@example.com          # a link to set a new password
```

Nobody registers on their own: a Kite on a server runs commands, so an account is handed out. The first one is made on the server with `kite users add`. After that an admin invites people, in the dashboard under **Settings > People** or with `kite users invite`: the result is a link (`https://your-kite/#invite=kinv_…`) that the invited person opens to choose a password, and that signs them in. An invitation names an email address or leaves it to whoever opens it, carries the role the account gets, works once, and lasts three days unless you say otherwise (at most 30). Kite sends no email; you pass the link on yourself. In the desktop and Android apps, where a link cannot be opened, the code at its end is pasted on the sign-in page under "I have an invitation".

Someone who forgot their password asks an admin for a reset link (**Settings > People > Manage**, or `kite users reset`): it works once, for a day, sets a new password and ends the account's sign-ins everywhere. Only the hash of a link's code is stored, links not used yet are listed under People and can be withdrawn there, and the routes that take a code count wrong ones per address, as the sign-in does.

Under People an admin also changes roles and removes accounts. The last admin account cannot be demoted or removed, and nobody removes the account they are signed in with. In **Settings** every account sees the devices it is signed in on (browser, system, address, since when) and can sign each one out.

A password is stored as a PBKDF2-SHA256 hash with its own salt. A sign-in lasts seven days, also across restarts and updates of the server (the database keeps only a hash of its token), and every sign-in, refusal, sign-out and password change is in the audit log. So is every change an admin makes to accounts and links (an invitation, a reset link, a role, a removal, a withdrawn link with its id, kind and email); when the record cannot be written, the change is not made and the answer is `500`. An account changes its own password in the dashboard under Settings (`POST /auth/password/change` with `{current, new}` and the sign-in's token); that, like `kite users password`, ends the account's other sign-ins. Failed sign-ins are counted per address (like requests with a wrong key), per account and address, and per account. The per-account limit stops guessing spread over many addresses without locking the owner out: an address with no failures of its own still gets in with the right password, and a valid key or sign-in is served even from an address that is locked out. Lockouts are in the audit log; `kite users unlock <email>` (or Unlock under People, `POST /users/{id}/unlock`) ends one at once.

With at least one account the dashboard asks for an email and a password; the API key form stays one click away.

## A machine for every session

```yaml
sandbox:
  isolation: container
  image: kite-box     # built from scripts/box/Dockerfile
  memory: 2g          # per machine; leave out for no limit
  cpus: "1.5"
```

The first command of a session starts a container named `kite-<session id>`. It sees the session's workspace (mounted at the same path) and nothing else of the server. Commands run as the user Kite runs as, so files keep their owner, and that user may use `sudo` inside the machine: an agent installs what a task needs there, and no other session sees it. The deny rules `sudo` and `doas` of `policy.deny_commands` therefore do not apply under this isolation; the command behind them is judged by every other rule as if it stood alone (`sudo mkfs` is refused like `mkfs`), and `su` stays refused. A session without the network permission gets a machine without a network, and a machine follows its session: when the permission changes, so does the machine's network. Machines with the network are on a network of their own (`kite-boxes`), where one machine cannot reach another; when that network cannot be made, a session that needs the network gets no machine (and an error) rather than one on Docker's default bridge. Root inside a machine starts with no capabilities and gets back only what `sudo apt-get` needs (CHOWN, DAC_OVERRIDE, FOWNER, FSETID, SETUID, SETGID, KILL, AUDIT_WRITE): it cannot send raw packets, make device nodes, mount, or change the network. `sandbox.container.userns` passes `--userns` (for Podman, `keep-id`), and `sandbox.container.no_sudo: true` starts machines with `no-new-privileges`, which takes `sudo` away from the agent where nothing has to be installed. When Kite makes the machines' network and runs as root on Linux, it closes the cloud's metadata service (169.254.169.254) and Azure's platform endpoint (TCP to 168.63.129.16) to all containers in the `DOCKER-USER` chain itself. Run as another user (as the setup script below does), it cannot, and says once in its log which `iptables` commands to run as root; the setup script installs them as the `kite-firewall` service.

A machine nobody has used for 30 minutes is stopped and wakes with the next command, with everything installed still there. A task's Stats in the dashboard show the machine, the memory it uses, and buttons to put it to sleep, wake it, or reset it to a fresh one; Settings list all machines for an admin. A restart or an update of the server leaves the machines running. Deleting the session deletes its machine. Stopping a command ends it inside the machine, with everything it started.

What this mode does not do: the machine is a container, not a virtual machine, and root inside it keeps the capabilities `sudo` and a package manager need, so it is as strong as the container runtime (user-namespace remapping in the Docker daemon makes that root an unprivileged user of the server, and is worth turning on); files inside the workspace that the policy protects (`.env`) are laid over with empty mounts and the paths of `no_write` invariants, `.kite/project.yaml`, `.git/hooks` and `.git/config` are mounted read-only over the workspace. Those mounts are fixed when the machine is made: a protected file a later command was allowed to name stays hidden in the machine, and one created after the machine was made is not covered (the policy gate still refuses it). The whole of `.git` stays writable so that the agent can commit. Parallel writers (subagents that edit a copy of the workspace) keep their copies in `.kite/tmp/` inside the workspace, which git ignores, so that the session's machine sees them. Apps (MCP servers) are not put into a session's machine; they run under the system's own isolation, on the host, unless `plugins.isolation: container` gives each app a machine of its own (the image needs what the app runs, e.g. `node` for `npx`). The mode needs Docker and is not available when Kite itself runs on Windows. CI does not have Docker with the image, so its test (`TestMachineRunsCommands`) runs only where `KITE_TEST_CONTAINER=1` is set; it was run on an Ubuntu 24.04 server.

## Azure, step by step

`scripts/azure/setup-vm.sh` sets up a fresh Ubuntu 24.04 VM: Docker, the machine image, Kite as a systemd service that listens on localhost, Caddy in front of it with a certificate from Let's Encrypt, and the first account.

**The `docker` group is root on the host.** The script puts the `kite` user in it, because Kite starts the machines. Anyone who takes over the Kite process (or an app running on the host beside it) can start a container that mounts `/` and so owns the server. The machines themselves do not get that access, but everything that runs as `kite` on the host does. Ways to narrow it: `KITE_APPS_IN_CONTAINER=1` makes the script set `plugins.isolation: container`, so apps run in machines and not as `kite` on the host; rootless Docker (`dockerd-rootless-setuptool.sh` for the `kite` user) takes root away entirely, but the script does not set it up yet: the memory and CPU limits of machines then need cgroup v2 delegation, which was not tested.

```sh
az group create -n kite -l westeurope
az vm create -g kite -n kite --image Ubuntu2404 --size Standard_B2s \
  --admin-username azureuser --generate-ssh-keys --public-ip-sku Standard \
  --public-ip-address-dns-name <a-name-of-yours>
az vm open-port -g kite -n kite --port 80,443 --priority 900
# on the VM (ssh azureuser@<a-name-of-yours>.westeurope.cloudapp.azure.com):
sudo KITE_HOST=<a-name-of-yours>.westeurope.cloudapp.azure.com KITE_VERSION=v0.3.56 \
     KITE_ADMIN_EMAIL=you@example.com KITE_ADMIN_PASSWORD_FILE=/root/kite-admin-password \
     bash setup-vm.sh
```

Model provider keys go into `/etc/kite/env` (readable by root only), one `KITE_<PROVIDER>_API_KEY=...` per line, followed by `sudo systemctl restart kite`. Run the script again with another `KITE_VERSION` to update: it sets only its own keys under `server:` and `sandbox:` in the configuration, and what you changed beside them stays.

## The desktop app

```yaml
# config.yaml on your computer
app:
  remote: https://<a-name-of-yours>.westeurope.cloudapp.azure.com
```

With `app.remote` set, `kite app` opens that Kite in the app window and starts no server on your computer. The window shows only the dashboard's own pages: a link to another site, single sign-on included, opens in the default browser, because the window has no address bar to show where a page comes from.
