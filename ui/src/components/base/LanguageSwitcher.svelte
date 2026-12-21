<script>
    import { _, locale } from "svelte-i18n";
    import { DEFAULT_LOCALE, supportedLocales } from "@/i18n";
    import { onDestroy } from "svelte";

    let selected = DEFAULT_LOCALE;

    const unsubscribe = locale.subscribe((value) => {
        selected = value || DEFAULT_LOCALE;
    });

    onDestroy(() => {
        unsubscribe();
    });

    function handleChange(event) {
        locale.set(event.target.value);
    }
</script>

<div class="language-switcher">
    <i class="ri-global-line" aria-hidden="true" />

    <select
        aria-label={$_("common.action.checkLocale")}
        id="app-language"
        class="switcher-select"
        bind:value={selected}
        on:change={handleChange}
    >
        {#each supportedLocales as option}
            <option value={option.code}>{option.label}</option>
        {/each}
    </select>
</div>

<style>
    .language-switcher {
        display: inline-flex;
        align-items: center;
        position: relative;
        font-size: var(--smFontSize);
    }

    i {
        position: absolute;
        left: 10px;
        pointer-events: none;
        font-size: 16px;
        color: var(--txtHintColor);
    }

    .switcher-select {
        border-radius: var(--btnRadius);
        border: 1px solid var(--baseAlt2Color);
        background-color: var(--baseColor);
        color: var(--txtPrimaryColor);
        padding: 0 6px 0 32px;
        font-size: inherit;
        cursor: pointer;
    }
    select:focus-visible {
        outline: 2px solid var(--infoColor);
    }
</style>
