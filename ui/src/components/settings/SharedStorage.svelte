<script>
    import { _ } from "svelte-i18n";
    import ApiClient from "@/utils/ApiClient";
    import { addErrorToast, addSuccessToast } from "@/stores/toasts";
    import ServiceChoice from "./ServiceChoice.svelte";
    import S3Fields from "./S3Fields.svelte";

    const endpoint = "/api/storage/providers";
    const builtInName = "bosbase-s3";
    let providers = [];
    let builtIn;
    let current;
    let external = false;
    let selectedId = "";
    let draft;
    let loading = true;
    let busy = false;
    let failed = false;

    $: selected = external ? providers.find((p) => p.id === selectedId) : builtIn;
    $: changed = selected ? selected.id !== current?.id : external;

    load();

    async function load() {
        loading = true;
        failed = false;
        try {
            const { items } = await ApiClient.send(endpoint, {});
            const shared = items.filter((p) => p.shared);
            builtIn = shared.find((p) => p.name.toLowerCase() === builtInName);
            providers = shared.filter((p) => p !== builtIn);
            current = shared.find((p) => p.enabled && p.isDefault);
            reset();
        } catch (err) {
            failed = true;
            ApiClient.error(err);
        } finally {
            loading = false;
        }
    }

    function reset() {
        external = current ? current !== builtIn : !builtIn?.enabled;
        selectedId = (external && current?.id) || providers.find((p) => p.enabled)?.id || "";
        draft = { enabled: true, name: "", region: "us-east-1", forcePathStyle: false };
    }

    async function save() {
        if (busy || !changed) return;
        busy = true;
        try {
            if (selected) {
                await ApiClient.send(endpoint + "/" + selected.id, {
                    method: "PATCH", body: { isDefault: true },
                });
            } else {
                const { name, bucket, region, accessKey, secret, forcePathStyle } = draft;
                if (name.trim().toLowerCase() === builtInName) {
                    addErrorToast($_("services.invalidName"));
                    return;
                }
                await ApiClient.send(endpoint, {
                    method: "POST",
                    body: {
                        name, bucket, region, endpoint: draft.endpoint, accessKey, secretKey: secret,
                        forcePathStyle, type: "s3", shared: true, isDefault: true,
                    },
                });
            }
            addSuccessToast($_("common.message.applyNewSetting"));
            await load();
        } catch (err) {
            ApiClient.error(err);
        } finally {
            busy = false;
        }
    }

    async function test() {
        busy = true;
        try {
            await ApiClient.send(endpoint + "/" + selected.id + "/test", { method: "POST" });
            addSuccessToast($_("services.tested"));
        } catch (err) {
            ApiClient.error(err);
        } finally {
            busy = false;
        }
    }
</script>

<form class="panel m-b-base" autocomplete="off" on:submit|preventDefault={save}>
    <h3>{$_("services.storage")}</h3>
    <p class="txt-sm txt-hint m-t-xs">{$_("services.sharedHint")}</p>
    {#if loading}
        <span class="loader" />
    {:else if failed}
        <button class="btn btn-outline" type="button" on:click={load}>{$_("common.action.refresh")}</button>
    {:else}
        <ServiceChoice service="storage" bind:external available={!!builtIn?.enabled} disabled={busy} />
        {#if !builtIn?.enabled}
            <div class="alert alert-warning">{$_("services.unavailable")}</div>
        {/if}
        {#if external && providers.length}
            <div class="form-field">
                <label for="shared-provider">{$_("services.provider")}</label>
                <select id="shared-provider" bind:value={selectedId} disabled={busy}>
                    {#each providers as provider}
                        <option value={provider.id} disabled={!provider.enabled}>{provider.name}</option>
                    {/each}
                    <option value="">{$_("services.add")}</option>
                </select>
            </div>
        {/if}
        {#if selected}
            <div class="sub-panel details">
                {#each ["endpoint", "bucket", "region"] as key}
                    <div>
                        <div class="txt-sm txt-hint">{$_("page.setting.content.fileStorage." + key)}</div>
                        <span class="txt-mono">{selected[key]}</span>
                    </div>
                {/each}
            </div>
        {:else if external}
            <p class="txt-hint m-b-sm">{$_("services.keys")}</p>
            <div class="form-field">
                <label for="provider-name">{$_("services.name")}</label>
                <input id="provider-name" required bind:value={draft.name} />
            </div>
            <S3Fields toggleLabel="" bind:config={draft} configKey="sharedS3" />
        {/if}
        <div class="flex panel-actions flex-wrap">
            {#if selected?.enabled}
                <button type="button" class="btn btn-outline" on:click={test} disabled={busy}>
                    {$_("services.test")}
                </button>
            {/if}
            <div class="flex-fill" />
            {#if changed && current}
                <button type="button" class="btn btn-transparent" on:click={reset} disabled={busy}>
                    {$_("common.action.cancel")}
                </button>
            {/if}
            <button type="submit" class="btn" disabled={!changed || busy}>{$_("common.action.save")}</button>
        </div>
    {/if}
</form>

<style>
    .details {
        display: grid;
        grid-template-columns: 2fr 1fr 1fr;
        gap: 12px;
        overflow-wrap: anywhere;
    }
    @media (max-width: 640px) {
        .details { grid-template-columns: 1fr; }
    }
</style>
