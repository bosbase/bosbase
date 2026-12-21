(() => {
    // Apply the saved theme before styles load to avoid a flash on startup.
    const root = document.documentElement;
    let preference;
    try {
        preference = localStorage.getItem("pb.theme");
    } catch {}
    root.dataset.preference = ["light", "dark"].includes(preference) ? preference : "system";
    root.dataset.theme = root.dataset.preference === "system"
        ? (matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light")
        : preference;
})();
