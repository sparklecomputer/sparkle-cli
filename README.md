# sparkle

The command line for [Sparkle](https://www.sparkle.ai). Talk or type to Sparkle and watch
the moments appear, then get your test events as signed webhooks on localhost, with no tunnel.

## Install

With Homebrew:

```sh
brew install --cask sparklecomputer/tap/sparkle-cli
```

With the install script, on macOS and Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/sparklecomputer/sparkle-cli/main/install.sh | sh
```

With Go 1.25 or later, on any system:

```sh
go install github.com/sparklecomputer/sparkle-cli/cmd/sparkle@latest
```

Windows binaries are on the [releases page](https://github.com/sparklecomputer/sparkle-cli/releases).

## Start

### 1. Log in

```sh
sparkle login
```

It asks for an API key from the dashboard, or reads one piped in with `--api-key-stdin`. Use a test key:
test keys are never billed.

### 2. See it work

Talk into your microphone:

```sh
sparkle mic
```

Or type a conversation:

```text
$ sparkle chat --as Sam
Sam> Okay, let's go with the two-year term.
       ◆ decision           Sam · Go with the two-year term
Sam> Dana: And I'll get the SSO fix out by Friday.
       ◆ request.do         Dana · Ship the SSO fix by Friday
```

### 3. Build with it

Send your test events to the server you're building, and make some in another terminal with `mic` or
`chat`:

```text
$ sparkle listen --forward-to localhost:3000/sparkle
Forwarding test events to localhost:3000/sparkle. Ctrl-C stops.
14:02:11  conversation.created  cnv_2kd7q1v9x4m8r2t6b3ny sparkle chat
       → conversation.created  204  9ms
14:02:17  ◆ decision           Sam · Go with the two-year term
       → moment.detected  204  12ms
```

## Commands

| Command                                          | What it does                                                    |
| ------------------------------------------------ | --------------------------------------------------------------- |
| `sparkle mic`                                    | Talk into your microphone; `--tab` adds a meeting in a browser tab |
| `sparkle chat`                                   | Type a conversation, or pipe in your own speech-to-text         |
| `sparkle listen --forward-to …`                  | Get your organization's test events on localhost                |
| `sparkle play call.vtt`                          | Play a transcript as a live call                                |
| `sparkle import call.vtt`                        | Send a finished call at once and list its moments               |
| `sparkle trigger moment.detected --forward-to …` | Send a signed sample event to your handler, offline             |
| `sparkle moments test moments/*.yaml`            | Check custom moments against labelled turns, for CI             |
| `sparkle secret`                                 | Print the secret that signs forwarded events                    |
| `sparkle login`, `logout`, `whoami`              | Save, forget and check API keys                                 |
| `sparkle doctor`                                 | Check the settings in use and that the API answers              |

`sparkle <command> --help` has examples of each.

Transcripts are WebVTT, SRT, plain text with one `Name: what they said` per line, or JSON.

## Webhooks on localhost

`sparkle listen --forward-to` sends your server every test event of the organization, whatever created
the conversation, as Sparkle's webhooks would arrive there: the same body, headers and kind of signature.
It is for development and refuses live keys. For live events, use webhooks, which are retried.

Your handler verifies them with the secret `sparkle secret` prints. It is made once on each computer and
stays the same, so it goes in your `.env` once. To sign with a secret your app already has, set
`SPARKLE_WEBHOOK_SECRET` before running the command.

Each event is sent once, in order. When your server fails, or doesn't answer within 30 seconds, the next
one is sent all the same. After a dropped connection, `listen` picks up where it was, and says so when
events were missed that Sparkle no longer holds. It can miss events without knowing, as in a long outage.

`play`, `chat` and `mic` take `--forward-to` too, to forward only the conversation they start. They send
`moment.detected` and `conversation.ended`, with less about the call than a webhook: `moment.detected` has
no `data.conversation`, and the metadata in `conversation.ended` is empty. To get those on localhost, use
`listen`, or `trigger` for a sample.

## Test custom moments in CI

Keep a custom moment in a file, with conversations whose turns say whether it should fire:

```yaml
name: pricing_objection
when: The customer pushes back on price or asks for a discount.
not_when: Price is only mentioned, or asked about without resistance.
tests:
  - name: over budget
    turns:
      - speaker: Priya
        text: Is that per seat?
      - speaker: Tom
        text: Yes, billed yearly.
      - speaker: Priya
        text: That's well over our budget.
        fire: true
```

`sparkle moments test` exits with 1 when the moment misses a turn or fires on a wrong one. It saves
nothing, and waits when it reaches the limit of 10 evaluations a minute.

## Scripts

Output is text on a terminal and JSON when piped, or with `--json`. `listen`, `play`, `chat`, `mic`
and `import` print one object per line: Sparkle's events as they are, plus `cli.conversation`, `cli.turn` and
`cli.forward`.

```sh
sparkle play call.vtt | jq -r 'select(.type == "moment.detected") | .data.text'
```

Results go to stdout and everything else to stderr. The exit code is 0 for success, 1 for a failure, 2
for wrong usage and 130 when interrupted.

## Keys and settings

`SPARKLE_API_KEY` is used first, then the key `login` saved in the OS keychain, or in a file only you can
read where there is no keychain. A live key works only with `--live`, because live conversations are
billed, and never with `listen`.

| Variable                 | What it sets                                                            |
| ------------------------ | ----------------------------------------------------------------------- |
| `SPARKLE_API_KEY`        | The API key                                                             |
| `SPARKLE_WEBHOOK_SECRET` | The secret that signs forwarded events                                  |
| `SPARKLE_BASE_URL`       | Another API server, `/public/v1` included                               |
| `SPARKLE_CONFIG_DIR`     | A folder to keep keys in, as a file, instead of the keychain            |
| `NO_COLOR`               | Turns colors off                                                        |

## The microphone

`sparkle mic` opens a page served on 127.0.0.1 that streams your microphone to Sparkle. The page never
has your API key, and other websites can't use it. Sparkle stores the transcript and no audio. Each
source counts toward your transcription minutes.
