using System.Reflection;
using System.Text.Json;
using System.Threading.Channels;

namespace Cage.Windows;

internal sealed class AppUpdater : IDisposable
{
    public static string Version => typeof(AppUpdater).Assembly.GetCustomAttribute<AssemblyInformationalVersionAttribute>()?.InformationalVersion ?? "development";
    public static string Root => Path.Combine(Backend.Root, "updates");
    private readonly Action<Dictionary<string, object?>> changed;
    private readonly Dictionary<string, object?> state = new() { ["phase"] = "idle", ["currentVersion"] = Version, ["message"] = "" };

    public AppUpdater(Action<Dictionary<string, object?>> changed, Action quit, Action reconnect, Func<string>? readPublisher = null, Action<string>? report = null, Func<bool>? canUpgradeUnsigned = null, bool standaloneCLI = false)
    {
        _ = quit; _ = reconnect; _ = readPublisher; _ = report; _ = canUpgradeUnsigned; _ = standaloneCLI;
        this.changed = changed;
    }

    // Online auto-updates are disabled in Codex Cage builds.
    public bool Installing => false;

    public Dictionary<string, object?> Handle(string operation)
    {
        if (operation is not ("status" or "check" or "install" or "complete" or "cancel"))
            throw new InvalidDataException("更新操作无效");
        state["phase"] = "current";
        state["currentVersion"] = Version;
        state["latestVersion"] = Version;
        state["officialUpgrade"] = false;
        state["retryable"] = false;
        state["retryAt"] = "";
        state["message"] = "Codex Cage 独立定制版（已禁用自动更新）";
        Publish();
        return new(state);
    }

    private void Publish() => changed(new Dictionary<string, object?>(state));

    // The desktop calls this on its UI thread, just like Handle. Only the
    // background writer touches the pipe while workbench events are published.
    public async Task<int> RunCLI(Stream input, Stream output, UpdateClients clients, CancellationToken lifetime = default)
    {
        _ = input; _ = clients;
        var ch = Channel.CreateBounded<Dictionary<string, object?>>(1);
        ch.Writer.TryWrite(CliUpdate.Status("current", "Codex Cage 独立定制版（已禁用自动更新）"));
        ch.Writer.Complete();
        await CliUpdate.WriteProgress(ch.Reader, output, lifetime);
        return 0;
    }

    private void Change(string phase, string message, bool retryable = false, string retryAt = "")
    {
        if (phase is "current" or "manual") state["officialUpgrade"] = false;
        state["phase"] = phase; state["message"] = message; state["retryable"] = retryable; state["retryAt"] = retryAt; Publish();
    }

    public void MarkReady()
    {
        if (!Guid.TryParse(Environment.GetEnvironmentVariable("CAGE_UPDATE_CONFIRMATION"), out var token)) return;
        Directory.CreateDirectory(Root); UpdatePolicy.PlainPath(Root);
        File.WriteAllText(Path.Combine(Root, "launch-" + token + ".json"), JsonSerializer.Serialize(new { version = Version }));
        Change("current", "Codex Cage 已更新至 " + Version);
        Environment.SetEnvironmentVariable("CAGE_UPDATE_CONFIRMATION", null);
    }

    public void Dispose() { }
}

internal sealed record InstallPlan(string Archive, string Digest, string Version, string Publisher,
    string Target, int ParentPid, long ParentStartTicks, string Confirmation, bool UnsignedSource = false, UpdateClients? Clients = null,
    bool ReportPreparationFailure = false);
