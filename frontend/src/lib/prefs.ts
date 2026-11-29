import { createElement, useCallback, useEffect, useRef } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { Navigate } from "react-router";
import { api } from "../api/client";
import type { Me, UserPrefs } from "../api/types";
import { queryClient } from "./queryClient";

/**
 * User preferences, saved per user on the server (backend/data/users/<id>.json) through /api/me/prefs. They live in the
 * ["me"] query, so every component showing one (profile page, chat model picker, fiber tab) updates together. A change
 * shows at once and is sent in the background; if saving fails the server's copy is reloaded.
 */
export type Prefs = UserPrefs;

export const ME_KEY = ["me"] as const;

export const DEFAULT_PREFS: Prefs = { chatModel: null, startPage: "/devices", fiberTreeSort: "worst" };

export const START_PAGES: { to: string; label: string }[] = [
  { to: "/devices", label: "Devices" },
  { to: "/fiber", label: "Fiber health" },
  { to: "/access", label: "Access id lookup" },
  { to: "/network/unreachable", label: "Unreachable devices" },
  { to: "/metrics", label: "Metrics" },
  { to: "/chat", label: "Assistant" },
];

export const useMe = () => useQuery({ queryKey: ME_KEY, queryFn: api.me, staleTime: Infinity });

/** Current value outside React (e.g. when a chat message is sent). Defaults until /api/me has loaded. */
export function getPref<K extends keyof Prefs>(key: K): Prefs[K] {
  return queryClient.getQueryData<Me>(ME_KEY)?.prefs[key] ?? DEFAULT_PREFS[key];
}

function setLocal(patch: Partial<Prefs>) {
  queryClient.setQueryData<Me>(ME_KEY, (me) => (me ? { ...me, prefs: { ...me.prefs, ...patch } } : me));
}

export function useSavePrefs() {
  return useMutation({
    mutationFn: (patch: Partial<Prefs>) => api.updatePrefs(patch),
    onMutate: (patch) => setLocal(patch),
    onSuccess: (prefs) => setLocal(prefs),
    onError: () => queryClient.invalidateQueries({ queryKey: ME_KEY }),
  });
}

export function usePref<K extends keyof Prefs>(key: K): [Prefs[K], (v: Prefs[K]) => void] {
  const me = useMe();
  const save = useSavePrefs();
  const value = me.data?.prefs[key] ?? DEFAULT_PREFS[key];
  const { mutate } = save;
  const set = useCallback((v: Prefs[K]) => mutate({ [key]: v } as Partial<Prefs>), [key, mutate]);
  return [value, set];
}

// Before preferences moved to the server they were kept in this browser. Upload them once, then forget them.
const LEGACY_KEYS: { [K in keyof Prefs]: string } = {
  chatModel: "pms.chat.model",
  startPage: "pms.pref.startPage",
  fiberTreeSort: "pms.pref.fiberTreeSort",
};

/** Mounted once (Layout): moves preferences saved in this browser to the server if the server has none yet. */
export function useMigrateLocalPrefs() {
  const me = useMe();
  const save = useSavePrefs();
  const done = useRef(false);
  useEffect(() => {
    if (!me.data || done.current) return;
    done.current = true;
    const local: Partial<Record<keyof Prefs, string>> = {};
    try {
      for (const [k, storageKey] of Object.entries(LEGACY_KEYS) as [keyof Prefs, string][]) {
        const v = localStorage.getItem(storageKey);
        if (v) local[k] = v;
      }
    } catch {
      return; /* storage unavailable */
    }
    if (!Object.keys(local).length) return;
    const prefs = me.data.prefs;
    const serverUntouched = (Object.keys(DEFAULT_PREFS) as (keyof Prefs)[]).every((k) => prefs[k] === DEFAULT_PREFS[k]);
    const forget = () => { for (const k of Object.keys(local)) localStorage.removeItem(LEGACY_KEYS[k as keyof Prefs]); };
    if (serverUntouched) save.mutate(local as Partial<Prefs>, { onSettled: forget });
    else forget();
  }, [me.data, save]);
}

/** "/" goes to the start page chosen on the profile page (Devices by default, or if the profile cannot load). */
export function StartPage() {
  const me = useMe();
  if (me.isPending) return null;
  return createElement(Navigate, { to: me.data?.prefs.startPage ?? DEFAULT_PREFS.startPage, replace: true });
}
