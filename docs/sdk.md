# Browser SDK

A small script, under 4 KB, that sends page views and events from a website or web app to your own server.
Every event is kept until the server has stored it, so a dropped connection loses nothing.

## Add it

The page **Get started** of a new project shows this tag with your address and write key filled in. Paste it
into the `<head>` of every page:

```html
<script>
  window.meltedfunnel = { q: [] };
  for (const m of ['capture', 'identify', 'reset', 'register', 'opt_in_capturing', 'opt_out_capturing'])
    meltedfunnel[m] = (...a) => meltedfunnel.q.push([m, ...a]);
</script>
<script async src="https://stats.example.com/mf.js" data-key="[YOUR WRITE KEY]"></script>
```

Page views now come in by themselves, also when a single-page app changes the address. The first part lets you call
`meltedfunnel.capture()` before the script has arrived. If it never does, those calls do nothing and
your page works as before.

An npm package comes with version 1.0. Its functions are the same:

```ts
import { init, capture } from 'meltedfunnel';

init('[YOUR WRITE KEY]', { api_host: 'https://stats.example.com' });
capture('order_completed', { total: 42 });
```

A write key is visible in the page. It can only add events, never read them. If someone misuses it, revoke it in
Settings and use another.

## Functions

Names follow PostHog's posthog-js.

| Call | What it does |
|---|---|
| `capture(event, properties)` | Records an event |
| `identify(id)` | Says who the visitor is, after a signup or login. Their earlier events join the same person. It's fine to call it on every page |
| `reset()` | Starts a new visitor. Call it after a logout, or the next user of the computer counts as the same person |
| `register(properties)` | Adds these properties to every later event, until the page is loaded again |
| `opt_out_capturing()` | Records nothing from now on, and deletes the visitor's ID and waiting events, also those of other tabs |
| `opt_in_capturing()` | Records again |
| `get_distinct_id()` | The visitor's ID, once the script has loaded |

## Settings

| For `init` | On the tag | What it does |
|---|---|---|
| `api_host` | from `src` | The address of your server |
| `capture_pageview: false` | `data-capture-pageview="false"` | Records no page views by itself |
| `opt_out_capturing_by_default: true` | `data-opt-out-capturing-by-default` | Records nothing and sets no cookie until you call `opt_in_capturing()` |
| `debug: true` | `data-debug` | Says in the console why an event was not recorded or not stored |

**If you need consent first,** use `data-opt-out-capturing-by-default` and call `opt_in_capturing()` when the visitor
agrees. The choice is kept for a year, for all subdomains.

## What it records

| Property | Example |
|---|---|
| `$current_url`, `$host`, `$pathname` | `https://www.example.com/pricing` |
| `$referrer` | `https://news.example.org/post`, or `$direct` |
| `utm_source` and all other `utm_` values | `newsletter` |
| `$browser`, `$os`, `$device_type` | `Firefox`, `Windows`, `Desktop` |
| `$lib`, `$lib_version` | `web`, `0.9.0` |

A page view is an event named `$pageview`. Addresses are recorded without their query and fragment, because these
often hold emails and password reset tokens. Clicks, form contents and IP addresses are not recorded. The server
doesn't know a visitor's country, so add it with `register()` if your site does.

Crawlers are skipped, and so are browsers that a program controls. That includes your own browser tests.

## Cookies

| Cookie | Holds | Kept for |
|---|---|---|
| `mf_id` | A random ID, or the one from `identify()` | A year after the last visit |
| `mf_consent` | The choice of someone who opted in or out | A year |

They are set for the whole domain, so that a visit to `www.example.com` and a signup on `app.example.com` belong
to one person. Safari deletes them after seven days without a click, tap or key press on the site.

## How events get through

- Events wait in `localStorage` and are sent every 3 seconds, or as soon as there are 20. The newest 1,000 are kept.
- Waiting events belong to their write key. If you change the key, those that weren't sent yet are not added to the
  other project.
- When the page is closed, what is left is sent in a request that outlives it.
- If the server doesn't answer, the script tries again after about 1, 2, 4 seconds and so on, up to a minute, and on
  the next page. An event that arrives twice is stored once.
- Event times are those of the visitor's clock. A wrong one isn't corrected.

## If nothing arrives

- **`write key is not valid` in the console:** the key was revoked, or belongs to another server.
- **Your page has a content security policy:** allow your server in `script-src` and `connect-src`, and the
  inline part of the tag.
- **Your page uses HTTPS:** the server needs it too. See [Running meltedfunnel](operations.md).
- **An ad blocker:** events go to `/i/v1/e`, which the list EasyPrivacy lets through; we check that every week. Other lists, or an address such as `analytics.example.com`, may still be blocked.
- **Anything else:** add `data-debug` to the tag and look at the console.
