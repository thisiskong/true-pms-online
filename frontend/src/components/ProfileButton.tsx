import { NavLink } from "react-router";
import { useMe } from "../lib/prefs";
import { cx } from "./ui";

export const initials = (name: string) =>
  name.trim().split(/\s+/).slice(0, 2).map((w) => w[0]?.toUpperCase() ?? "").join("") || "?";

/** Header avatar: opens the full profile page (/profile). */
export function ProfileButton() {
  const me = useMe();
  const name = me.data?.name ?? "";
  return (
    <NavLink to="/profile" aria-label={name ? `Profile and settings for ${name}` : "Profile and settings"} title={name ? `${name}: profile & settings` : "Profile & settings"}
      className={({ isActive }) => cx("grid size-9 place-items-center rounded-full border text-sm font-semibold transition-colors",
        isActive ? "border-zinc-400 bg-zinc-100 text-zinc-900" : "border-zinc-200 bg-white text-zinc-700 hover:bg-zinc-100")}>
      {name ? initials(name) : (
        <svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden>
          <circle cx="12" cy="8" r="4" /><path d="M4 21a8 8 0 0 1 16 0" />
        </svg>
      )}
    </NavLink>
  );
}
