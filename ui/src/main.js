import "@fontsource-variable/geist";
import "@fontsource-variable/geist-mono";
import App from "./App.svelte";
import "./i18n";

const app = new App({
    target: document.getElementById("app"),
});

export default { app };
