using System;
using System.IO;
using System.Threading;

// Standalone native-argv fixture. It has no code that can start ADB.
public static class MockAdb
{
    private const string Target = "192.0.2.90:5555";
    private const string Alternate = "[2001:db8::2]:5555";
    private const string Sensitive = "opaque-secret-fixture WiFiPassword! Bearer fake-bearer-value alice@example.test 198.51.100.77 fe80::23 00:11:22:33:44:55";

    public static int Main(string[] args)
    {
        var mode = Environment.GetEnvironmentVariable("MOCK_ADB_MODE") ?? "ok";
        var log = Environment.GetEnvironmentVariable("MOCK_ADB_LOG");
        if (log != null)
            File.AppendAllText(log, System.Diagnostics.Process.GetCurrentProcess().Id + "\t" +
                String.Join("\t", args) + Environment.NewLine);

        if (args.Length == 1 && args[0] == "devices")
            return List(mode);

        // Hardware regression check: Station Lite adbd only supports allocating a pty.
        // Passing -T or -n produces this exact error from adb.
        for (int i = 0; i < args.Length; i++)
        {
            if (args[i] == "-n" || args[i] == "-T")
            {
                Console.Error.WriteLine("error: device only supports allocating a pty");
                return 1;
            }
        }

        if (args.Length != 4 || args[0] != "-s" || args[1] != (mode == "multi" ? Alternate : Target) ||
            args[2] != "shell")
            return 91;

        var cmd = args[3];

        if (cmd == "uname -m")
        {
            if (mode == "timeout") Hang();
            if (mode == "offline-after") { Console.Error.WriteLine("adb: error: device offline " + Sensitive); return 1; }
            if (mode == "unauthorized-after") { Console.Error.WriteLine("error: device unauthorized " + Sensitive); return 0; }
            if (mode == "error-after") { Console.Error.WriteLine("adb.exe: error: device '" + Target + "' not found"); return 1; }
            if (mode == "error-pty") { Console.Error.WriteLine("error: device only supports allocating a pty"); return 1; }
            if (mode == "flood") Console.Error.WriteLine(new string('X', 310000));
        }

        switch (cmd)
        {
            case "uname -m": return Output("aarch64", mode);
            case "cat /proc/sys/kernel/osrelease": return Output("4.9.68-" + Sensitive.Split(' ')[0], mode);
            case "getconf LONG_BIT":
                if (mode == "cmd-fail") { Console.Error.WriteLine("sh: getconf: not found"); return 0; }
                return Output("32", mode);
            case "id -u": return Output("2000", mode);
            case "cat /proc/device-tree/model": return Output(mode == "filter-model" ? Sensitive : "Yandex Station Micro v1.2\0", mode);
            case "getenforce":
                if (mode == "cmd-fail") { Console.Error.WriteLine("sh: getenforce: not found"); return 0; }
                return Output("Enforcing", mode);
            case "cat /sys/fs/selinux/enforce":
                if (mode == "cmd-fail") { Console.Error.WriteLine("cat: can't open '/sys/fs/selinux/enforce': No such file or directory"); return 0; }
                return Output("1", mode);
            case "cat /proc/meminfo": return Output("MemTotal: 123456 kB\nMemAvailable: 80000 kB\nSwapTotal: 0 kB\n" + Sensitive, mode);
            case "cat /proc/asound/cards": return Output("0 [AXG]: " + Sensitive, mode);
            case "cat /proc/asound/pcm": return Output("00-01: " + Sensitive + "\n00-02: playback", mode);
            case "ls /dev/snd/":
                return Output(mode == "pty-only"
                    ? "controlC0    pcmC0D1c    pcmC0D2p    " + Sensitive
                    : "controlC0\npcmC0D1c\npcmC0D2p\n" + Sensitive, mode);
            case "aplay -l": return Output("card 0: HW " + Sensitive + ", device 2: " + Sensitive, mode);
            case "arecord -l": return Output("card 0: HW, device 1: capture", mode);
            case "amixer get 'PDM Gain'": return Output("Simple mixer control 'PDM Gain',0\nLimits: 0 - 48\n: values=36\n" + Sensitive, mode);
            case "amixer get 'SPK mute'": return Output("Simple mixer control 'SPK mute',0\nItem0: 'off'", mode);
            case "amixer get 'Master'": Console.Error.WriteLine(Sensitive); return 1;
            case "ls /sys/class/leds/":
                return Output(mode == "pty-only"
                    ? "micro:red:ring1    micro:green:ring1    micro:blue:ring1    " + Sensitive
                    : "micro:red:ring1\n" + Sensitive, mode);
            case "grep -H . /sys/class/leds/micro:*/brightness": return Output("/sys/class/leds/micro:red:ring1/brightness:7", mode);
            case "cat /proc/bus/input/devices":
                return Output(mode == "pty-only"
                    ? "N: Name=\"gpio-keys\"\nH: Handlers=event0\n\nN: Name=\"adc_keys\"\nH: Handlers=event1\n\nN: Name=\"private-" + Sensitive + "\"\nH: Handlers=event99"
                    : "N: Name=\"mic_switch\"\nH: Handlers=kbd event0\n\nN: Name=\"private-" + Sensitive + "\"\nH: Handlers=event99", mode);
            case "ls /dev/input/": return Output(mode == "pty-only" ? "event0   event1" : "", mode);
            case "ps -A -o PID,PPID,NAME":
                return Output(mode == "pty-only"
                    ? "PID PPID NAME\n512 1 maind\n1752 1 /data/openquasar/soloist\n777 512 maind --token \"" + Sensitive + "\""
                    : "PID PPID NAME\n512 1 maind\n513 1 quasar_launcher2\n777 512 maind --token \"" + Sensitive + "\"", mode);
            case "fuser /dev/snd/*": Console.Error.WriteLine(Sensitive); return Output(mode == "pty-only" ? "1752" : "512", mode);
            case "cat /proc/mounts":
                return Output(mode == "pty-only"
                    ? "/dev/root / squashfs ro,relatime 0 0\n198.51.100.77:/private /data ext4 rw,noexec,key=opaque-secret-fixture 0 0"
                    : "198.51.100.77:/private /data ext4 rw,noexec,key=opaque-secret-fixture 0 0\n/dev/root /system ext4 ro 0 0", mode);
            case "df -k /data":
                return Output(mode == "pty-only"
                    ? "Filesystem 1K-blocks Used Available Use% Mounted on\n/dev/root 245760 150000 95760 61% /"
                    : "198.51.100.77:/private 12345 1000 11345 10% /data", mode);
            case "command -v amixer": return Output("/system/bin/amixer", mode);
            case "command -v aplay": return Output("/system/bin/aplay", mode);
            case "command -v arecord": return Output("/system/bin/arecord", mode);
            case "ls -d /system/vendor/quasar/led_util": return Output("/system/vendor/quasar/led_util", mode);
            case "ls -d /system/vendor/quasar/ledpatterns": return Output("/system/vendor/quasar/ledpatterns", mode);
            case "ls -d /system/vendor/quasar/set_volume.sh": return Output("/system/vendor/quasar/set_volume.sh", mode);
            case "ls -d /data/openquasar": return Output("/data/openquasar", mode);
            default: return 92;
        }
    }

    private static int List(string mode)
    {
        if (mode == "timeout-list") Hang();
        Console.WriteLine("List of devices attached");
        if (mode == "empty") return 0;
        if (mode == "multi")
        {
            Console.WriteLine(Target + "\toffline");
            Console.WriteLine(Alternate + "\tdevice");
            return 0;
        }
        Console.WriteLine(Target + "\t" + (mode == "offline" || mode == "unauthorized" ? mode : "device"));
        if (mode == "list-error") { Console.Error.WriteLine("adb: error: " + Sensitive); return 1; }
        if (mode == "invalid-list") Console.WriteLine("invalid row -- " + Sensitive);
        return 0;
    }

    private static int Output(string text, string mode = "ok")
    {
        if (mode == "pty-only")
        {
            // Simulate PTY: ONLCR translates \n into \r\r\n on Windows ADB, along with ANSI styling and escape sequences
            string pty = text.Replace("\r\n", "\n").Replace("\n", "\r\r\n");
            Console.Write("\x1b[?2004l\x1b[32m" + pty + "\x1b[0m\r\r\n");
            return 0;
        }
        Console.WriteLine(text);
        return 0;
    }

    private static void Hang()
    {
        Console.WriteLine(Sensitive);
        Console.Error.WriteLine(Sensitive);
        Thread.Sleep(30000);
    }
}
