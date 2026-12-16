// codex egress transport: SChannel TLS 1.2 sender with exact byte control.
//
// Why this exists: codex's API client on Windows uses SChannel (native-tls),
// TLS 1.2, ja3 6a5d235e, and puts Host at header position 12. curl_cffi
// (BoringSSL) cannot emit that hello; curl.exe emits it but forces Host first.
// .NET SslStream uses the same SChannel SSPI AND leaves every HTTP byte to the
// caller, so the codex bridge writes the exact request itself.
//
// Protocol (dumb pipe, the Python bridge decides everything):
//   argv: --target HOST --port N [--proxy HOST:PORT] [--proxy-auth USER:PASS]
//         [--sni NAME] [--insecure] [--read-timeout-ms N]
//   stdin : raw request bytes (request line + headers + body), exact
//   stdout: raw response bytes (status line + headers + body), streamed as they
//           arrive, so the bridge can relay SSE in real time
//   stderr: one diagnostic line on failure
//   exit  : 0 ok, 1 transport error, 2 bad args, 3 proxy CONNECT refused
using System;
using System.IO;
using System.Net.Sockets;
using System.Net.Security;
using System.Security.Authentication;
using System.Security.Cryptography.X509Certificates;
using System.Text;

class CodexXport {
    static string ReadLine(Stream s) {
        // Read one CRLF-terminated line (ASCII) without buffering past it.
        var sb = new StringBuilder();
        int prev = -1, b;
        while ((b = s.ReadByte()) != -1) {
            if (prev == '\r' && b == '\n') { sb.Length -= 1; return sb.ToString(); }
            sb.Append((char)b);
            prev = b;
        }
        return sb.ToString();
    }

    static int Main(string[] argv) {
        string target = null, proxy = null, proxyAuth = null, sni = null;
        int port = 443, readTimeoutMs = 1800000;
        bool insecure = false;
        for (int i = 0; i < argv.Length; i++) {
            switch (argv[i]) {
                case "--target": target = argv[++i]; break;
                case "--port": port = int.Parse(argv[++i]); break;
                case "--proxy": proxy = argv[++i]; break;
                case "--proxy-auth": proxyAuth = argv[++i]; break;
                case "--sni": sni = argv[++i]; break;
                case "--insecure": insecure = true; break;
                case "--read-timeout-ms": readTimeoutMs = int.Parse(argv[++i]); break;
            }
        }
        if (target == null) { Console.Error.WriteLine("--target required"); return 2; }
        if (sni == null) sni = target;

        byte[] request;
        using (var stdin = Console.OpenStandardInput())
        using (var ms = new MemoryStream()) {
            byte[] tmp = new byte[16384]; int r;
            while ((r = stdin.Read(tmp, 0, tmp.Length)) > 0) ms.Write(tmp, 0, r);
            request = ms.ToArray();
        }

        try {
            string connHost = proxy != null ? proxy.Substring(0, proxy.LastIndexOf(':')) : target;
            int connPort = proxy != null ? int.Parse(proxy.Substring(proxy.LastIndexOf(':') + 1)) : port;
            var tcp = new TcpClient();
            tcp.Connect(connHost, connPort);
            tcp.NoDelay = true;
            Stream raw = tcp.GetStream();

            if (proxy != null) {
                var sb = new StringBuilder();
                sb.Append("CONNECT ").Append(target).Append(':').Append(port).Append(" HTTP/1.1\r\n");
                sb.Append("Host: ").Append(target).Append(':').Append(port).Append("\r\n");
                if (proxyAuth != null) {
                    string b64 = Convert.ToBase64String(Encoding.ASCII.GetBytes(proxyAuth));
                    sb.Append("Proxy-Authorization: Basic ").Append(b64).Append("\r\n");
                }
                sb.Append("\r\n");
                byte[] cb = Encoding.ASCII.GetBytes(sb.ToString());
                raw.Write(cb, 0, cb.Length); raw.Flush();
                string status = ReadLine(raw);
                while (ReadLine(raw).Length > 0) { }        // drain CONNECT response headers
                if (status.IndexOf(" 200") < 0) {
                    Console.Error.WriteLine("proxy CONNECT refused: " + status);
                    return 3;
                }
            }

            RemoteCertificateValidationCallback val =
                insecure ? (RemoteCertificateValidationCallback)((a, b, c, d) => true) : null;
            var ssl = new SslStream(raw, false, val);
            // No ALPN: this overload sends no application_layer_protocol_negotiation
            // extension, which is exactly codex's hello (6a5d235e). An overload that
            // takes SslClientAuthenticationOptions with ApplicationProtocols would add
            // ext 16 and change the ja3 to 51c688a0.
            ssl.AuthenticateAsClient(sni, null, SslProtocols.Tls12, false);

            ssl.Write(request, 0, request.Length); ssl.Flush();
            ssl.ReadTimeout = readTimeoutMs;

            var stdout = Console.OpenStandardOutput();
            byte[] buf = new byte[16384]; int n;
            try {
                while ((n = ssl.Read(buf, 0, buf.Length)) > 0) { stdout.Write(buf, 0, n); stdout.Flush(); }
            } catch (IOException) { /* server closed or read timeout: end of response */ }
            stdout.Flush();
            return 0;
        } catch (Exception ex) {
            Console.Error.WriteLine("ERR " + ex.GetType().Name + ": " + ex.Message);
            return 1;
        }
    }
}
