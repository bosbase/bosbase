import { derived, readable, writable } from "svelte/store";

const media = window.matchMedia("(prefers-color-scheme: dark)");
const systemDark = readable(media.matches, (set) => {
    const update = () => set(media.matches);
    update();
    media.addEventListener("change", update);
    return () => media.removeEventListener("change", update);
});

export const theme = writable(document.documentElement.dataset.preference || "system");
export const darkMode = derived([theme, systemDark], ([$theme, $systemDark]) =>
    $theme === "system" ? $systemDark : $theme === "dark",
);

darkMode.subscribe((dark) => {
    document.documentElement.dataset.theme = dark ? "dark" : "light";
});

export function setTheme(value) {
    theme.set(value);
    document.documentElement.dataset.preference = value;
    try {
        localStorage.setItem("pb.theme", value);
    } catch {
        // Keep the preference in memory when browser storage is disabled.
    }
}
