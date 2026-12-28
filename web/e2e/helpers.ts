import type { APIRequestContext, Page } from '@playwright/test';
import { expect } from '@playwright/test';
import type { Board, List, Project } from '../src/lib/api';

export async function demo(request: APIRequestContext): Promise<number> {
  const { results }: List<Project> = await (await request.get('/api/projects/')).json();
  const found = results.find((p) => p.is_demo);
  if (!found) throw new Error('start the server with DEMO_DATA=1');
  return found.id;
}

/** A board of its own for one test, with the charts of the demo board. */
export async function copyBoard(request: APIRequestContext, project: number, name: string): Promise<number> {
  const path = `/api/projects/${project}/dashboards/`;
  const { results }: List<Board> = await (await request.get(path)).json();
  const { filters, tiles }: Board = await (await request.get(`${path}${results[0].id}/`)).json();
  const made = await request.post(path, { data: { name, filters, tiles: tiles.map(({ insight }) => ({ insight: { name: insight.name, query: insight.query } })) } });
  expect(made.status()).toBe(201);
  return (await made.json()).id;
}

export const removeBoard = (request: APIRequestContext, project: number, id: number) => request.delete(`/api/projects/${project}/dashboards/${id}/`);

export async function choose(page: Page, label: string, option: string) {
  await page.getByRole('button', { name: new RegExp(`^${label}`) }).click();
  await page.getByRole('option', { name: option, exact: true }).click();
}

/** Fails a test on any error in the page's console, which is also where a broken content policy shows. */
export function watch(page: Page) {
  const errors: string[] = [];
  page.on('console', (m) => { if (m.type() === 'error') errors.push(m.text()); });
  page.on('pageerror', (e) => errors.push(e.message));
  return errors;
}
