/** What the server says when it refuses: https://posthog.com/docs/api has the same fields. */
export class ApiError extends Error {
  constructor(readonly status: number, message: string) { super(message); }
}

let signedOut = () => {};
/** Calls f when the server no longer knows this session. */
export const onSignedOut = (f: () => void) => { signedOut = f; };

export async function request<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  let response: Response;
  try {
    response = await fetch(`/api${path}`, { method, signal, headers: body ? { 'Content-Type': 'application/json' } : {}, body: body ? JSON.stringify(body) : undefined });
  } catch (e) {
    if (signal?.aborted) throw e;
    throw new ApiError(0, 'The server does not answer.');
  }
  if (response.status === 204) return undefined as T;
  const answer = await response.json().catch(() => null);
  if (response.ok && answer !== null) return answer as T;
  if (response.status === 401 && path !== '/login') signedOut();
  throw new ApiError(response.status, sentence(answer?.detail ?? `The server answered with status ${response.status}.`));
}

const sentence = (s: string) => s[0].toUpperCase() + s.slice(1) + (/[.?!]$/.test(s) ? '' : '.');

export interface List<T> { results: T[] }
export interface Project { id: number; name: string; is_demo: boolean; api_token?: string; events_from?: string }
export interface Key { id: number; kind: 'write' | 'read' | 'delete'; name: string; hint: string; created_at: string; value?: string }
export interface Deletion { id: number; status: 'pending' | 'hidden' | 'wiped'; distinct_ids: number; events: number; created_at: string }
export interface Property { key: string; type: 'event'; operator: 'exact' | 'is_not'; value: string }
export interface BoardFilters { date_from: string; date_to?: string; properties: Property[] }
export interface Insight { id: number; name: string; query: unknown }
export interface Board { id: number; name: string; filters: BoardFilters; tiles: { insight: Insight }[] }
export interface Person { distinct_ids: string[]; first_seen_at: string; last_seen_at: string; event_count: number }
export interface StoredEvent { uuid: string; event: string; distinct_id: string; timestamp: string; properties: Record<string, unknown> }

export const inProject = (id: number, path: string) => `/projects/${id}${path}`;

const columns = ['uuid', 'event', 'distinct_id', 'timestamp', 'properties'] as const;
export interface EventsAsk { personId?: string; event?: string; orderBy?: string[]; limit?: number; offset?: number; after: string; before: string }

export async function askEvents(project: number, ask: EventsAsk, signal?: AbortSignal): Promise<{ events: StoredEvent[]; more: boolean }> {
  const { results, hasMore } = await request<{ results: unknown[][]; hasMore: boolean }>('POST', inProject(project, '/query/'), { query: { kind: 'EventsQuery', select: columns, ...ask } }, signal);
  const events = results.map((row) => Object.fromEntries(columns.map((c, i) => [c, row[i]])) as unknown as StoredEvent);
  return { events: events.map((e) => ({ ...e, properties: typeof e.properties === 'string' ? JSON.parse(e.properties) : e.properties })), more: hasMore };
}
