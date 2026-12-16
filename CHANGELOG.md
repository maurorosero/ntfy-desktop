# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

- Nothing yet.

## [0.4.4] - 2026-12-16

### Fixed

- Un mensaje ya entregado no se vuelve a mostrar, aunque el historial se haya vaciado desde el menú.
- La suscripción de ntfy contesta con todo lo que comparte el segundo del `since` —y con el topic entero cuando no puede resolver el id—, así que al reconectar volvían mensajes ya vistos. Hasta ahora los frenaba el historial, que es justo lo que el menú puede vaciar: al limpiarlo, la próxima reconexión los mostraba otra vez.
- El cliente ahora guarda aparte los identificadores que ya entregó, sin depender del historial, y el historial que exista al arrancar se marca como entregado para que la primera conexión tras actualizar tampoco repita.

## [0.4.3] - 2026-12-16

### Fixed

- El cursor de lectura ya no retrocede y no se notifica un mensaje anterior a él. Cuando el `since` no está en la caché, el servidor contesta con el topic entero en vez de dar un error: esos mensajes volvían como nuevos y arrastraban el cursor hacia atrás, de modo que cada reconexión empezaba desde un punto más viejo — con 48 horas de caché, el topic completo.

## [0.4.2] - 2026-12-16

### Fixed

- Cada topic tiene su propia suscripción, con su propio cursor. La suscripción de ntfy acepta un solo `since` y ese valor pertenece a un topic: compartirlo hacía que el servidor contestara los demás desde el principio de su caché, así que al reiniciar o reconectar llegaban mensajes ya entregados. Se veía poco mientras el historial los descartaba; al vaciarlo desde el menú, se volvían a notificar todos.
- El botón Reconnect del menú ahora avisa a todas las suscripciones: antes era un canal que despertaba a una sola, y con una suscripción por topic se habría quedado corto.
- El historial tampoco guarda dos veces el mismo mensaje: una copia idéntica se descarta y una distinta —marcada como leída, por ejemplo— se sigue escribiendo, que es como el archivo persiste los cambios.
- Y el demonio anunciaba la reanudación dos veces en el arranque: el bloque que la calculaba antes del bucle quedó sin uso.

## [0.4.1] - 2026-12-15

### Fixed

- The README and the changelog that travel inside the package describe this release instead of an old pre-release, and a release notes body that comes out empty now fails the pipeline instead of publishing without notes.

## [0.4.0] - 2026-12-15

### Added

- The client shows an icon in the desktop's notification area, as a StatusNotifierItem, with a menu that works without a terminal and needs no GTK and no Qt.
- The tray icon says how many messages are waiting, in its menu and its tooltip, and updates without a restart.
- The tray menu lists the newest messages by title; choosing one marks everything up to it as read and opens its link when it has one.
- The tray can silence notifications for 30 minutes, one hour or two hours; the icon says until when, the messages keep arriving to the history, and the pause ends on its own.
- The tray can clear the stored messages after asking first, and the read cursor stays where it was: clearing is not forgetting what was read.
- The tray can reconnect the subscription without restarting the service, re-reading the read cursor from disk so a change made meanwhile takes effect.
- When the client runs as a user service, the tray offers to restart it; the order leaves through a transient unit so the restart survives the process that asked for it.
- `history --skip` discards the stored messages and the read cursor, so a backlog already read somewhere else does not come back on the next start.
- `history --mark-read <id>` marks every message up to that one as read and moves the read cursor there, so what arrived after stays unread.
- A message can make a sound, by priority: the desktop is asked for its own sound and, when it ignores it, the client plays a file with `pw-play`, `paplay`, `aplay` or `ffplay`. At most one sound every five seconds.

### Changed

- The subscription resumes from a read cursor kept in its own file, so emptying the local history no longer makes the client read back from the server what was already seen.

### Fixed

- The client notices when the server no longer caches the point it was resuming from, forgets that point and says so once, instead of asking for it again on every retry.

## [0.3.6] - 2026-11-24

### Fixed

- Messages already stored in the history are no longer notified again when the client restarts. The subscription resumes from a single point for every topic, so a topic that stayed quiet makes the others re-read what you already saw; those messages are now recognised in the history and skipped, and their decisions are not asked a second time.

## [0.3.5] - 2026-11-21

### Added

- The configuration can be written, checked and changed from the terminal: `ntfy-desktop config` runs a
  wizard that writes only what you confirm, `--check` verifies file, server, credentials and every
  topic and exits with 0, 2, 3, 4 or 5, and `--set` or `config topic --add/--remove` change one thing
  at a time. The password never travels as an argument.
- The configuration can also be done from the desktop: `ntfy-desktop config --gui` asks the same five
  steps — server, credentials, topics, verification and summary — with one native dialog per step,
  using kdialog on Plasma and zenity elsewhere. Cancelling a dialog writes nothing, a server that does
  not answer can still be saved after the summary warns about it, and the password has a dialog of its
  own: it never appears in the summary, in the log or in the argument list. Without either dialog tool
  the wizard says so and continues in the terminal.

## [0.3.2] - 2026-11-20

### Added

- The daemon keeps the local history: every message it receives is stored, and `ntfy-desktop history`
  lists what arrived while nobody was looking. What was published while the daemon was stopped is
  recovered from the server on the next start, and a message stops being unread once you answer its
  decision or open the notification.

### Changed

- The package says what it cannot do: after installing or upgrading, the client running in the
  graphical session keeps the previous binary, because a package cannot restart another person's user
  service. `packaging/scripts/postinstall.sh` prints the two commands that fix it.

### Fixed

- The release did not hand its packages to the apt repository: the workflow token lacked the
  permission to start another workflow, so the step answered 403. The release workflow now carries
  `actions: write`, and a tag reaches `apt` without anyone asking by hand.


## [0.3.0] - 2026-11-20

### Added

- Subscribe to several ntfy topics at once by writing them comma separated in `topic`, for example
  `topic = "casa, pruebas"`. One connection delivers them all, each message keeps its own topic, and
  `publish` asks which one to use when the configuration names more than one.

### Fixed

- The release did not reach the apt repository: a release published with the workflow token does not
  fire the `release` event, so the repository job never ran. The release now asks for it by name, and
  `apt` sees the new version without a manual step.

## [0.2.0] - 2026-11-20

### Added

- Every release also publishes an apt and an rpm repository on GitHub Pages:
  `apt install ntfy-desktop` after adding the key and the source, and `dnf install`
  likewise. Both are signed with a key of their own, not with a personal one, and old
  versions stay installable.
- A tag on `main` delivers the release: `.github/workflows/release.yml` checks that the tag sits on
  the merge commit of the release pull request and that the version exists in this file, and then
  builds and publishes `.deb` and `.rpm` packages for `amd64` and `arm64` — binary in `/usr/bin`, menu
  entry, icons, user unit and docs — plus the plain `tar.gz` archives and `checksums.txt`. The version
  inside each binary comes from the tag.
- Run as a daemon: `--daemon` subscribes, shows every message as a notification and asks for the
  decisions its actions carry, until it is told to stop. `SIGTERM` and `SIGINT` end it in well under
  a second, killing any dialog it opened, and the log goes to stderr at a level set by `--log-level`
  or the `log-level` key.
- The user unit in `packaging/` starts it with the graphical session and restarts it if it aborts.
- Show a message's actions in a native desktop dialog — `kdialog` on Plasma, `zenity` on GNOME — with
  the sender's own labels, and run the chosen action: open its link or call its URL. One dialog at a
  time, with the pending count in the title; closing it leaves the request in the queue, and a
  request nobody answers before its deadline is answered as expired.
- Show each message as a native desktop notification: the message title and body, the urgency that
  matches its priority, a timeout of 30 to 60 seconds, and the message link opening in the desktop's
  browser when the notification is clicked.
- `ntfy-desktop history` lists the messages kept in a local history: date, topic, title and the first
  line of each. `--unread` narrows the listing to the ones that have not been read yet, and the store
  keeps the last 500 messages under the user cache directory, dropping the oldest as new ones arrive.
- Load the configuration file and subscribe to an ntfy topic's JSON stream, with optional HTTP Basic
  authentication and automatic reconnection.
- Publish a message to a topic with `publish`: the body is read from stdin, so it is never taken for a
  flag, and `--title`, `--priority`, `--tags`, `--click` and `--markdown` set what it carries. It
  authenticates like the daemon, prints the id the server assigned and reports a refused publish
  (HTTP 403) with the reason to look at.

### Changed

- A decision with two actions is asked with real buttons instead of a list: kdialog's `--yesnocancel`
  and zenity's `--question` both rename their buttons from the catalog, so answering is one click
  instead of picking a row and then pressing OK. One action gets a single button; three or more keep
  the list, which now carries the way out once and is sized to show every row. The dialog also wears
  the urgency of the message as its icon: warning at priority 4 and above, information at 2 and
  below, a question otherwise.
- The queue waits a quarter of a second before opening the first dialog of a batch, so the counter in
  the title says how many are waiting behind it: three messages that arrive together read
  "Decision (1 of 3)" instead of "Decision".
- `install.sh` installs and enables the user unit along with the binary, the menu entry and the icons,
  and writes it with the real path of the installed binary instead of assuming `/usr/bin`. The unit
  goes to `<prefix>/share/systemd/user/`, which systemd --user already searches, so a prefix other
  than `~/.local` works too. `--bin-only` installs the binary and nothing else.
- The unit no longer blocks the history: it runs with `ProtectHome=read-only`, and now lists
  `~/.cache/ntfy-desktop` among the paths it may write, where the store lives.
- Releases are prepared with a dossier and written by an agent; `main` exists only on the remote.

### Fixed

- The apt repository listed its packages as `apt/pool/...` while the repository URL already ends
  in `/apt`, so every download was a 404. The index is now built from inside `apt/`, and
  `apt-get download ntfy-desktop` fetches the package whose checksum the index announces.
- The first delivery attempt stopped before publishing anything: goreleaser only builds from a
  clean tree, and the release notes were written inside it. They now go outside the work tree,
  so a tag on `main` reaches the packages without a manual step.
- zenity exits 1 for its extra button, the same code as its own cancel button, so a rejection on
  GNOME was read as "no answer" and the request stayed pending. The client now sets `ZENITY_EXTRA`
  when it starts the dialog, which zenity reads to give that button its own code.

## [0.1.0] - 2026-11-20

### Added

- CHANGELOG entries are now written as fragments in `.changes/unreleased/` and assembled at release time by `tools/changelog.sh`.

### Changed

- `devs` is the working branch and accepts direct pushes; `main` only receives releases through a pull request with a merge commit.

## [0.0.1] - 2026-11-20

First public skeleton. The binary does not connect to an ntfy server yet.

### Added

- Project scaffolding: `cmd/`, `internal/`, `assets/`, `packaging/`, `plan/`, `tools/`.
- Session environment detection: user (`os/user`), locale (`LC_ALL`, `LC_MESSAGES`, `LANG`,
  with `C`/`POSIX` falling back to `en`) and desktop family from `XDG_CURRENT_DESKTOP`.
- Dialog tool detection: `kdialog` preferred on KDE, `zenity` on GNOME, with fallback.
- Go toolchain bootstrap script that downloads go1.27.4 into `.toolchain/` and verifies its
  official sha256 before extracting. No system installation, no root.
- `Makefile` that resolves the toolchain from the repository, so no Go install is required.
- Unit tests for desktop classification, locale normalization and neutral-locale fallback.
- Pre-commit hooks: gofmt, go vet, go test, govulncheck, gitleaks and SPDX header check.
- GitHub Actions workflow: formatting, vet, tests, govulncheck, SPDX check, cgo-free build for
  `linux/amd64` and `linux/arm64`, and secret scanning.
- Dependabot configuration for Go modules and GitHub Actions.
- GoReleaser configuration for `linux/amd64` and `linux/arm64` with checksums.
- Application icon as SVG plus PNG at 64, 128, 256 and 512 px, and a 1280×640 banner.
- `.desktop` entry (validated with `desktop-file-validate`) and a hardened systemd user unit.
- Internationalization: gettext catalogs (`locales/<lang>/LC_MESSAGES/ntfy-desktop.po`)
  embedded in the binary with `//go:embed`, source language English, Spanish translation,
  fallback chain `es_PA -> es -> en` and `C`/`POSIX` mapping to `en`.
- `about.me` and `description.me` as the single source for the repository's About and
  Description; `tools/repo-meta.sh` syncs both (and the topics) to GitHub with `gh`.
- `install.sh`: installs without root into `~/.local` (or `--prefix`), with `--dry-run` and
  `--uninstall`; warns when the desktop's dialog tool is missing.
- CI now runs `staticcheck` and a DCO check on pull requests; `tools/hooks/dco.sh` verifies
  the `Signed-off-by` trailer against each commit author.
- License: GPL-3.0-or-later, with `LICENSE` and `NOTICE`.
- `CODE_OF_CONDUCT.md` (Contributor Covenant 2.1) and `SECURITY.md`.

### Known limitations

- No daemon mode yet: the systemd unit refers to `--daemon`, which arrives with milestone 1.
- Spanish is the only translation so far; English is the source language.
- GNOME support is scaffolded but unverified; there is no GNOME machine in the test setup.

[0.1.0]: https://github.com/maurorosero/ntfy-desktop/releases/tag/v0.1.0
[0.2.0]: https://github.com/maurorosero/ntfy-desktop/releases/tag/v0.2.0
[0.3.0]: https://github.com/maurorosero/ntfy-desktop/releases/tag/v0.3.0
[0.3.2]: https://github.com/maurorosero/ntfy-desktop/releases/tag/v0.3.2
[0.3.5]: https://github.com/maurorosero/ntfy-desktop/releases/tag/v0.3.5
[0.3.6]: https://github.com/maurorosero/ntfy-desktop/releases/tag/v0.3.6
[0.4.0]: https://github.com/maurorosero/ntfy-desktop/releases/tag/v0.4.0
[0.4.1]: https://github.com/maurorosero/ntfy-desktop/releases/tag/v0.4.1
[0.4.2]: https://github.com/maurorosero/ntfy-desktop/releases/tag/v0.4.2
[0.4.3]: https://github.com/maurorosero/ntfy-desktop/releases/tag/v0.4.3
[0.4.4]: https://github.com/maurorosero/ntfy-desktop/releases/tag/v0.4.4
[Unreleased]: https://github.com/maurorosero/ntfy-desktop/compare/v0.4.4...HEAD
[0.0.1]: https://github.com/maurorosero/ntfy-desktop/releases/tag/v0.0.1
