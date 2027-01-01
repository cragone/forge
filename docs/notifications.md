# Notifications and the installable app

forge is a PWA: install it from the browser (on iPhone and iPad, "Add to Home
Screen", then open it from there). It caches nothing, so it needs a connection.

## Flow

Runner reports, card reminders and repo activity are events. Each event goes to
the repo's event feed and webhooks, and to each user whose rule asks for it.
A rule's notifications show on the Notifications page and are pushed to the
user's devices (Web Push).

## Set up

1. On the Notifications page, press "Enable on this device".
2. On a repo's Notifications tab, add a rule, or:
   `forge notify add demo --events status.failure,card.due_soon,card.overdue`
3. `forge notify test` sends a test to your devices.

## Runner reports

The owner makes a key per runner: `forge report-key create demo ci`. It can
only post reports to that repo. Keep it in the runner's environment.

```sh
export FORGE_URL=https://git.example.com FORGE_REPORT_KEY=...
forge report demo --state failure --context deploy --message "health check failed"
```

Or without the forge binary:

```sh
curl -fsS -H "Authorization: Bearer $FORGE_REPORT_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"state":"success","context":"deploy","sha":"<commit>","url":"https://ci.example.com/runs/1"}' \
  https://git.example.com/api/repos/demo/report
```

`state` is `success` or `failure`. `context` (default `build`) names what ran,
and a rule's `--context 'deploy*'` narrows on it. Each key may post 60 reports
a minute. The route skips the login gate, because a runner has no browser
session.

## Card reminders

A card's scheduled date is its deadline. Cards that are in the done column or
whose issue is closed are skipped. By default a reminder goes out the day
before, on the day, and once when overdue, from 09:00 UTC. The owner changes
this per repo:

```sh
forge reminders set demo --days 7,1,0 --hour 8 --timezone America/New_York
```

Each reminder fires once per card and date. Moving the date arms it again.

## Server

Push needs `FORGE_WEBHOOK_KEY_FILE` (the NixOS module sets it): the server's
Web Push key is made on first use and stored sealed with it. The server must be
able to reach the browsers' push services over HTTPS. Notifications are kept 30
days.
