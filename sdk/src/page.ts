import type { Properties } from './index';

/** The version in package.json, filled in by build.mjs. */
declare const VERSION: string;

/** What every event says about the page and the browser. Names are PostHog's. */
export function describePage(): Properties {
  const properties: Properties = {
    // Without its query and fragment, which often hold emails and password reset tokens.
    $current_url: location.origin + location.pathname,
    $host: location.host,
    $pathname: location.pathname,
    $referrer: document.referrer.split(/[?#]/)[0] || '$direct',
    ...describeBrowser(),
    $lib: 'web',
    $lib_version: VERSION,
  };
  new URLSearchParams(location.search).forEach((value, name) => {
    if (name.startsWith('utm_')) properties[name] = value;
  });
  return properties;
}

const BROWSERS: [string, RegExp][] = [ // most of them also claim to be Chrome or Safari
  ['Edge', /Edg/], ['Opera', /OPR\/|Opera/], ['Samsung Internet', /SamsungBrowser/], ['Firefox', /Firefox|FxiOS/],
  ['Chrome', /Chrome|CriOS/], ['Safari', /Safari/],
];
const SYSTEMS: [string, RegExp][] = [
  ['iOS', /iPhone|iPad|iPod/], ['Android', /Android/], ['Windows', /Windows/], ['Mac OS X', /Mac OS X/], ['Chrome OS', /CrOS/], ['Linux', /Linux/],
];

function describeBrowser(): Properties {
  const agent = navigator.userAgent;
  const name = (list: [string, RegExp][]) => list.find(([, pattern]) => pattern.test(agent))?.[0] ?? 'Other';
  const iPad = /iPad/.test(agent) || (/Macintosh/.test(agent) && navigator.maxTouchPoints > 1); // an iPad says it is a Mac
  const tablet = iPad || (/Android/.test(agent) && !/Mobile/.test(agent));
  return {
    $browser: name(BROWSERS),
    $os: iPad ? 'iOS' : name(SYSTEMS),
    $device_type: tablet ? 'Tablet' : /Mobi/.test(agent) ? 'Mobile' : 'Desktop',
  };
}

/** Crawlers, and browsers that a program controls. A Cubot is a phone. */
export const isBot = () => navigator.webdriver || /(^|[^u])bot|crawl|spider|headless|lighthouse/i.test(navigator.userAgent);
