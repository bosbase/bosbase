<script>
    import { _ } from "svelte-i18n";
    import { theme, setTheme } from "@/stores/theme";

    const icons = { system: "computer", light: "sun", dark: "moon" };
</script>

<label title={$_("common.theme.label")}>
    <i class="ri-{icons[$theme]}-line" aria-hidden="true" />
    <select
        aria-label={$_("common.theme.label")}
        value={$theme}
        on:change={(event) => setTheme(event.currentTarget.value)}
    >
        {#each Object.keys(icons) as mode}
            <option value={mode}>{$_("common.theme." + mode)}</option>
        {/each}
    </select>
</label>

<style>
    label {
        position: relative;
        display: grid;
        place-items: center;
        width: 34px;
        height: 34px;
        flex-shrink: 0;
        border-radius: var(--baseRadius);
        font-size: 18px;
        color: var(--txtPrimaryColor);
    }
    label:hover, label:focus-within {
        background: var(--baseAlt1Color);
        color: var(--primaryColor);
    }
    label:focus-within {
        outline: 2px solid var(--primaryColor);
    }
    select {
        position: absolute;
        inset: 0;
        width: 100%;
        height: 100%;
        opacity: 0;
        cursor: pointer;
    }
</style>
