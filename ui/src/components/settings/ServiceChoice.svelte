<script>
    import { _ } from "svelte-i18n";

    export let service;
    export let external = false;
    export let available = true;
    export let disabled = false;
</script>

<div class="choices" role="group" aria-label={$_("services." + service)}>
    {#each [false, true] as custom}
        <label class:selected={external === custom}>
            <input
                type="radio"
                name={service}
                value={custom}
                bind:group={external}
                disabled={disabled || (!custom && !available)}
            />
            <span>
                <strong>{$_("services." + service + (custom ? "External" : "Internal"))}</strong>
                <small>{$_("services." + (custom ? "externalHint" : "internalHint"))}</small>
            </span>
        </label>
    {/each}
</div>

<style>
    .choices {
        display: grid;
        grid-template-columns: repeat(auto-fit, minmax(min(100%, 230px), 1fr));
        gap: 12px;
        margin: 16px 0 22px;
    }
    label {
        display: flex;
        gap: 12px;
        align-items: flex-start;
        border-radius: 9px;
        padding: 16px;
        border: 1px solid var(--baseAlt2Color);
        cursor: pointer;
    }
    label:hover { border-color: var(--baseAlt4Color); }
    label.selected { border-color: var(--txtPrimaryColor); }
    label:has(:disabled) { opacity: 0.6; cursor: default; }
    input[type="radio"] {
        appearance: auto;
        width: 16px;
        height: 16px;
        min-height: 0;
        flex: none;
        margin: 3px 0 0;
        cursor: inherit;
    }
    small {
        display: block;
        margin-top: 3px;
        font-size: var(--smFontSize);
        line-height: 1.5;
        color: var(--txtHintColor);
    }
</style>
