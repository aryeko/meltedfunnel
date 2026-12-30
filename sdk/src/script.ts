// The script that a tag loads. Calls that the page made before it arrived wait in meltedfunnel.q.
import * as sdk from './index';

type Call = [keyof typeof sdk, ...unknown[]];

const page = window as unknown as { meltedfunnel?: typeof sdk & { q?: Call[] } };
const tag = document.currentScript as HTMLScriptElement | null;

if (tag && !page.meltedfunnel?.init) { // twice on one page is once
  const calls = page.meltedfunnel?.q ?? [];
  const run = ([name, ...args]: Call) => (sdk[name] as (...args: unknown[]) => void)?.(...args);
  const first = (call: Call) => /^(register|opt_)/.test(call[0]); // they also apply to the first page view
  page.meltedfunnel = sdk;
  calls.filter(first).forEach(run);
  const { key = '', capturePageview, optOutCapturingByDefault, debug } = tag.dataset;
  sdk.init(key, {
    api_host: new URL('.', tag.src).href,
    capture_pageview: capturePageview !== 'false',
    opt_out_capturing_by_default: isOn(optOutCapturingByDefault),
    debug: isOn(debug),
  });
  calls.filter((call) => !first(call)).forEach(run);
}

function isOn(value?: string) {
  return value !== undefined && value !== 'false';
}
