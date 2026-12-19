<script lang="ts">
  import { onMount } from 'svelte';
  import { page } from '$app/stores';
  import { goto } from '$app/navigation';
  import { get } from 'svelte/store';
  import Icon from '$lib/components/Icon.svelte';
  import { calendar, calendarAccounts } from '$lib/api/endpoints';
  import {
    formatEventTime,
    formatRange,
    addDays,
    localMidnight,
    groupByDay,
    isToday,
    formatDayHeading
  } from '$lib/util/format';
  import type { Calendar, CalendarAccount, CalendarEvent } from '$lib/api/types';

  // Calendar: pick a calendar, step through two-week windows, see the events
  // of each day. Creating and editing events is not built yet.

  const WINDOW_DAYS = 14;

  let accounts: CalendarAccount[] = [];
  let calendars: Calendar[] = [];
  let events: CalendarEvent[] = [];
  let loading = true;
  let loadingEvents = false;
  let error = '';
  let selectedId = '';
  let windowStart = localMidnight(new Date());
  let windowEnd = addDays(windowStart, WINDOW_DAYS);
  let openEvent: CalendarEvent | null = null;

  onMount(async () => {
    try {
      const { accounts: list = [] } = await calendarAccounts.list();
      accounts = list.filter((a) => a.enabled);
      const all: Calendar[] = [];
      await Promise.all(
        accounts.map(async (a) => {
          const r = await calendar.calendars(a.id);
          for (const c of r.calendars ?? []) all.push(c);
        })
      );
      calendars = all;
      const wanted = get(page).url.searchParams.get('calendar');
      selectedId = all.find((c) => c.id === wanted)?.id ?? all[0]?.id ?? '';
    } catch {
      error = 'Could not load calendars.';
    }
    loading = false;
  });

  function select(id: string) {
    selectedId = id;
    goto(`/calendar?calendar=${id}`, { replaceState: true, keepFocus: true, noScroll: true });
  }

  // The event list follows the selected calendar and the visible window.
  let eventsKey = '';
  $: if (!loading) {
    const key = `${selectedId}|${windowStart.toISOString()}`;
    if (key !== eventsKey) {
      eventsKey = key;
      void loadEvents(key);
    }
  }

  async function loadEvents(key: string) {
    loadingEvents = true;
    openEvent = null;
    try {
      if (!selectedId) {
        events = [];
      } else {
        const r = await calendar.events(selectedId, windowStart.toISOString(), windowEnd.toISOString());
        if (key !== eventsKey) return; // a newer selection superseded this one
        events = r.events ?? [];
      }
    } catch {
      if (key === eventsKey) error = 'Could not load events.';
    } finally {
      if (key === eventsKey) loadingEvents = false;
    }
  }

  function shift(days: number) {
    windowStart = addDays(windowStart, days);
    windowEnd = addDays(windowStart, WINDOW_DAYS);
  }

  function today() {
    windowStart = localMidnight(new Date());
    windowEnd = addDays(windowStart, WINDOW_DAYS);
  }

  function byStart(a: CalendarEvent, b: CalendarEvent): number {
    if (a.allDay !== b.allDay) return a.allDay ? -1 : 1; // all-day events first
    return a.startAt.localeCompare(b.startAt);
  }

  $: grouped = groupByDay([...events].sort(byStart));
  $: days = [...grouped.keys()].sort();
  $: selected = calendars.find((c) => c.id === selectedId) ?? null;
</script>

<div class="app-shell">
  <div class="row" style="align-items: flex-start;">
    <div class="grow">
      <h1 class="title-large" style="margin-top: 0;">Calendar</h1>
      <p class="subtitle">Events synced from your CalDAV accounts.</p>
    </div>
    <a href="/accounts" class="btn ghost compact"><Icon name="accounts" size={16} /> Accounts</a>
  </div>

  {#if error}<p class="error">{error}</p>{/if}

  {#if loading}
    <p class="muted">Loading…</p>
  {:else if calendars.length === 0}
    <div class="empty-state card">
      <span class="icon-circle"><Icon name="calendar" size={28} /></span>
      <h2 style="margin-top: 0;">No calendars yet</h2>
      <p>Add a CalDAV account and sync it to see its calendars here.</p>
      <a href="/accounts" class="btn primary" style="margin-top: 0.75rem;">Add a calendar account</a>
    </div>
  {:else}
    <div class="card" style="padding: 0.75rem 0.9rem; margin-bottom: 1rem;">
      <div class="row" style="flex-wrap: wrap;">
        <select
          class="compact grow"
          value={selectedId}
          on:change={(e) => select(e.currentTarget.value)}
          aria-label="Calendar"
        >
          {#each calendars as c (c.id)}
            <option value={c.id}>{c.name || c.path}</option>
          {/each}
        </select>
        <div class="row tight">
          <button class="btn icon ghost compact" on:click={() => shift(-WINDOW_DAYS)} aria-label="Earlier" title="Earlier">
            <Icon name="chevron-left" size={18} />
          </button>
          <button class="ghost compact" on:click={today}>Today</button>
          <button class="btn icon ghost compact" on:click={() => shift(WINDOW_DAYS)} aria-label="Later" title="Later">
            <Icon name="chevron-right" size={18} />
          </button>
        </div>
      </div>
      <div class="muted tabular" style="margin-top: 0.4rem; font-size: 0.9rem;">
        {formatRange(windowStart, addDays(windowEnd, -1))}
      </div>
    </div>

    {#if loadingEvents}
      <p class="muted">Loading…</p>
    {:else if days.length === 0}
      <div class="empty-state card">
        <h2 style="margin-top: 0;">No events in this range</h2>
        <p>
          Nothing on “{selected?.name || 'this calendar'}” between
          {formatRange(windowStart, addDays(windowEnd, -1))}.
        </p>
      </div>
    {:else}
      <div class="calendar-grid">
        {#each days as day (day)}
          <div class="day-block">
            <h3 class:today={isToday(day)}>{formatDayHeading(day)}</h3>
            {#each grouped.get(day) ?? [] as ev (ev.id)}
              <button
                class="event-row"
                class:all-day={ev.allDay}
                on:click={() => (openEvent = openEvent?.id === ev.id ? null : ev)}
              >
                <span class="time">
                  {#if ev.allDay}All day{:else}{formatEventTime(ev, false)} – {formatEventTime(ev, true)}{/if}
                </span>
                <span>
                  <div class="summary">
                    {ev.summary || '(untitled event)'}
                    {#if ev.recurrenceRule}<span class="badge" style="margin-left: 0.4rem;">repeats</span>{/if}
                  </div>
                  {#if ev.location}<div class="where"><Icon name="globe" size={12} /> {ev.location}</div>{/if}
                  {#if openEvent?.id === ev.id && ev.description}
                    <div class="where" style="margin-top: 0.4rem; white-space: pre-wrap;">{ev.description}</div>
                  {/if}
                </span>
              </button>
            {/each}
          </div>
        {/each}
      </div>
    {/if}
  {/if}
</div>
