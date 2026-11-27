import { useSyncExternalStore } from "react";

const phoneQuery = "(max-width: 639px)"; // below Tailwind's sm

/** Whether the viewport is phone-sized (false where matchMedia is missing, e.g. jsdom). */
export function usePhone() {
  return useSyncExternalStore(
    (cb) => {
      if (typeof window.matchMedia !== "function") return () => {};
      const m = window.matchMedia(phoneQuery);
      m.addEventListener("change", cb);
      return () => m.removeEventListener("change", cb);
    },
    () => typeof window.matchMedia === "function" && window.matchMedia(phoneQuery).matches,
    () => false,
  );
}
