// Fails if EasyPrivacy, the list that most ad blockers use for analytics, blocks the SDK.
import { FiltersEngine, Request } from '@ghostery/adblocker';

const response = await fetch('https://raw.githubusercontent.com/easylist/easylist/gh-pages/easyprivacy.txt');
if (!response.ok) throw new Error(`no list: ${response.status}`);
const engine = FiltersEngine.parse(await response.text());

const blocked = (url, type) => {
  const { match, filter } = engine.match(Request.fromRawDetails({ url, type, sourceUrl: 'https://www.example.org/' }));
  return match && String(filter);
};

// The long path has been on the list since the SDK was written. If it isn't blocked, this check is broken.
if (!blocked('https://mf.example.org/i/v1/analytics/events', 'fetch')) throw new Error('the list did not load');
for (const host of ['mf.example.org', 'www.example.org', 'mf.example.net']) {
  for (const [path, type] of [['/mf.js', 'script'], ['/i/v1/e', 'fetch']]) {
    const rule = blocked(`https://${host}${path}`, type);
    if (rule) {
      console.error(`${host}${path} is blocked by ${rule}`);
      process.exitCode = 1;
    }
  }
}
if (!process.exitCode) console.log('EasyPrivacy lets the script and its events through');
