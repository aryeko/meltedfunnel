import type { Property } from './api';

/** "project_created" becomes "Project created". Only boards do this: in Explore, names stay as they are sent. */
export function humanize(name: string): string {
  if (name === '$identify') return 'Logged in';
  if (name === '$pageview') return 'Page viewed';
  const words = name.replace(/^\$/, '').replace(/([a-z])([A-Z])/g, '$1 $2').replace(/[_\-.]+/g, ' ').trim().toLowerCase();
  return words ? words[0].toUpperCase() + words.slice(1) : name;
}

const SIGNUP = /sign(ed)?[ _-]?up|regist(er|ered|ration)|account[ _-]created/i;
/** Guesses which event means that someone joined. */
export const guessSignup = (names: string[]) => names.find((n) => SIGNUP.test(n));

const countries = new Intl.DisplayNames('en', { type: 'region' });
/** A value of a property for people: "DE" of a country becomes "Germany". */
export function showValue(property: string, value: string): string {
  if (value === '') return '(empty)';
  if (/country/i.test(property) && /^[A-Z]{2}$/.test(value)) return countries.of(value) ?? value;
  return value;
}

export const showFilter = (p: Property) => `${p.key} ${p.operator === 'exact' ? 'is' : 'is not'} ${p.value}`;

export const plural = (n: number, one: string) => (n === 1 ? one : `${one}s`);
