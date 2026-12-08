# Changelog

## 0.2.0

- `trigger moment.detected` sends the call's title, metadata and link to the dashboard in
  `data.conversation`, as webhooks do, and the sample conversations have metadata too

## 0.1.0

The first version:

- `listen` follows an organization's test events and forwards them to localhost as signed webhooks
- `chat`, `play`, `mic` and `import` send a conversation and show its moments
- `trigger` sends a signed sample event offline
- `moments test` checks custom moments against labelled turns
