<div align="center">

<div align="center">
  <span style="font-size: 2.7em; font-weight: bold;">Phone MCP</span>
</div>
<br>
<a href="https://github.com/Alexius2408/phone-mcp/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/Alexius2408/phone-mcp"></a>
<img alt="Android" src="https://img.shields.io/badge/Android-Termux-3DDC84?logo=android&logoColor=white">

---

### Let Claude know your phone.

<br/>

A Claude connector that runs on your Android phone and lets Claude see what your phone can do, and use a few controls you allow.

<sub>Built with the help of [Claude Code](https://claude.com/claude-code).</sub>

</div>

---

## Why I built this

I often asked Claude things like "can my phone run this game?" or "why is my storage full?". Every time I had to look up my specs and copy them into the chat. Now Claude just checks.

## What Claude can do

**See** (you can switch each part off):
- Hardware specs: chip, RAM, screen, cameras, sensors
- Battery, storage, RAM, temperature
- Network: Wi-Fi, mobile data, signal
- Installed apps and how much space they use

**Do** (each one is *off*, *free* or *ask* – ask means you tap Allow on your phone first):
- Brightness, volume, flashlight, vibrate
- Do Not Disturb, Wi-Fi, Bluetooth
- Timers and alarms, open an app or a Settings page
- Screen timeout, auto-rotate, battery saver, location, NFC
- Hotspot on/off (experimental, off by default)

Your phone number, IMEI, IP and MAC addresses and your carrier are hidden.

Some things need [Shizuku](https://shizuku.rikka.app) (free). The installer asks if you want it, and you can always add it later with the **Install Shizuku** button in the settings app.

## Install

Open Termux and run:

```
curl -fsSL https://raw.githubusercontent.com/Alexius2408/phone-mcp/main/install.sh | bash
```

It also installs the [settings app](https://github.com/Alexius2408/mcp-settings) if you don't have it yet, and guides you through everything step by step.

At the end you add the connector in Claude: **Settings → Connectors → Add custom connector**, with the address the installer shows you.

> **Adding it in Claude:** leave everything else (advanced settings, OAuth client ID/secret, headers) empty, just as it is. After the password, tap **Authorize**. If it doesn't connect, tap **Connect** again – a new address often needs a moment, so 5 to 10 tries are normal. If it still doesn't work after that, something is broken: check the connector's **Logs** tab in the settings app.

## Uninstall

Open Termux and run:

```
curl -fsSL https://raw.githubusercontent.com/Alexius2408/phone-mcp/main/uninstall.sh | bash
```

It removes Phone MCP step by step, the same way it was installed: services, programs, settings, logins and logs. At the end it shows you how to remove the connector in Claude and the machine in Tailscale.

## How it works

1. **phone-mcp** runs in Termux and reads your phone's info with Termux:API and Shizuku.
2. **A login page** in front of it only lets Claude in with your password.
3. **Tailscale Funnel** gives it an https address so Claude can reach it.

Everything stays on your phone. Nothing is sent anywhere except to Claude, when Claude asks.

## Disclaimer

This is an independent project and is **not affiliated with Anthropic**.

## License

[CC BY-NC-SA 4.0](LICENSE) © 2026 Alexius2408

You can use, change and share it for free, as long as you don't make money with it and share your changes under the same license.
