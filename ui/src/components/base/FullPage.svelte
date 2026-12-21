<script>
    import Brand from "@/components/base/Brand.svelte";
    import PageWrapper from "@/components/base/PageWrapper.svelte";

    export let nobranding = false;
</script>

<PageWrapper class="full-page" center>
    <div class="auth-page">
        <slot name="actions" />
        <div class="wrapper wrapper-sm panel-wrapper">
            {#if !nobranding}
                <div class="block txt-center m-b-xs">
                    <Brand />
                </div>
                <div class="clearfix" />
            {/if}

            <slot />
        </div>
    </div>
</PageWrapper>

<style>
    .auth-page {
        display: flex;
        flex-direction: column;
        width: 100%;
        min-height: 100%;
    }
    .panel-wrapper {
        padding: clamp(20px, 4vw, 36px);
        margin: auto;
        background: var(--baseColor);
        border: 1px solid var(--baseAlt2Color);
        border-radius: 14px;
        box-shadow: 0 4px 18px var(--shadowColor);
        animation: slideIn 200ms;
    }
</style>
