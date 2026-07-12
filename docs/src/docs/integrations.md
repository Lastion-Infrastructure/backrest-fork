# Monitoring Integrations

Backrest can publish backup state to Home Assistant over MQTT and expose an aggregate health endpoint for HTTP monitors such as Uptime Kuma. Both integrations are configured under **Settings > Integrations**.

## Home Assistant MQTT

Enable the MQTT integration and provide a broker URL such as `tcp://homeassistant.local:1883`. Optional username and password authentication is supported. Backrest currently uses MQTT 3.1.1 over a plain TCP connection and publishes at QoS 0.

Backrest publishes retained Home Assistant discovery records and state sensors for the instance, every repository, and every backup plan. Entity states include `ok`, `pending`, `running`, `warning`, `unhealthy`, and `disabled`. The instance sensor includes the detailed enabled-run health report as JSON attributes.

The integration also publishes numeric sensors. Each plan exposes its latest completed backup time, duration, bytes scanned, bytes added, file warnings, and rolling 30-day success, warning, and failure counts. The Backrest instance exposes rolling 30-day bytes scanned, bytes added, and backup outcome counts across all plans. Byte, duration, and rolling count sensors include Home Assistant measurement metadata for charting; rolling values are not monotonic totals.

Backrest publishes an availability topic and republishes discovery when Home Assistant sends an `online` birth message to `<discovery-prefix>/status`. The default discovery prefix is `homeassistant` and the default state topic prefix is `backrest`.

## Uptime Kuma Health Check

Enable the advanced health endpoint and configure an access token. Add an HTTP monitor in Uptime Kuma using:

```text
http://backrest-host:9898/health/advanced?token=YOUR_TOKEN
```

The endpoint returns HTTP `200` when all enabled scheduled runs are healthy, HTTP `503` when an enabled run failed or is overdue, HTTP `401` for an invalid token, and HTTP `404` when advanced health is disabled.

The JSON response identifies each checked plan or repository task, its latest status, last and next run timestamps, and any unhealthy reason. Disabled resources, inactive schedules, and remote-owned repository maintenance schedules are excluded. Warnings are reported but do not make the overall endpoint unhealthy.

An overdue grace value of `0` uses the schedule-based default: 25% of interval schedules, bounded between one and 24 hours, or one hour for cron schedules.

## Disabling Resources

Repository and plan pages include a one-click disable control. Disabled resources remain visible and their history can still be viewed, but Backrest does not schedule or accept manual operations for them. Disabling a repository also prevents operations for every plan targeting it.
