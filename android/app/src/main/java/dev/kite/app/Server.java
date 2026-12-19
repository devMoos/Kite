package dev.kite.app;

import android.net.Uri;

import java.io.ByteArrayOutputStream;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.util.Locale;

/** Talking to the Kite server outside the page: addresses and plain requests. */
final class Server {
    private Server() {}

    static final class BadAddress extends Exception {
        final int message;

        BadAddress(int message) {
            this.message = message;
        }
    }

    /** An answer of the server: its status and its text. */
    static final class Answer {
        final int status;
        final String body;

        Answer(int status, String body) {
            this.status = status;
            this.body = body;
        }
    }

    /**
     * Turns what a person typed into the address of a server:
     * https://host[:port], with nothing after it. http is accepted for a
     * host inside one's own network only.
     */
    static String normalize(String typed) throws BadAddress {
        String s = typed == null ? "" : typed.trim();
        if (s.isEmpty()) throw new BadAddress(R.string.err_empty);
        if (!s.contains("://")) s = (isPrivateHost(hostOf("http://" + s)) ? "http://" : "https://") + s;
        Uri u = Uri.parse(s);
        String scheme = u.getScheme() == null ? "" : u.getScheme().toLowerCase(Locale.ROOT);
        String host = u.getHost() == null ? "" : u.getHost().toLowerCase(Locale.ROOT);
        if (host.isEmpty() || !(scheme.equals("https") || scheme.equals("http")) || u.getUserInfo() != null) {
            throw new BadAddress(R.string.err_address);
        }
        if (scheme.equals("http") && !isPrivateHost(host)) throw new BadAddress(R.string.err_http);
        String h = host.contains(":") ? "[" + host + "]" : host;
        return scheme + "://" + h + (u.getPort() > 0 ? ":" + u.getPort() : "");
    }

    private static String hostOf(String url) {
        String h = Uri.parse(url).getHost();
        return h == null ? "" : h.toLowerCase(Locale.ROOT);
    }

    /**
     * This device, or an address of the private ranges 10/8, 172.16/12 and
     * 192.168/16: the only places http is allowed. A name such as kite.lan
     * is not, because whoever runs the network's DNS decides what it means.
     */
    static boolean isPrivateHost(String host) {
        if (host.equals("localhost")) return true;
        String[] p = host.split("\\.");
        if (p.length != 4) return false;
        int[] n = new int[4];
        for (int i = 0; i < 4; i++) {
            try {
                n[i] = Integer.parseInt(p[i]);
            } catch (NumberFormatException e) {
                return false;
            }
            if (n[i] < 0 || n[i] > 255) return false;
        }
        return n[0] == 10 || n[0] == 127 || (n[0] == 192 && n[1] == 168) || (n[0] == 172 && n[1] >= 16 && n[1] <= 31);
    }

    /** GET base+path, with the sign-in when there is one. Never follows a redirect to another host. */
    static Answer get(String base, String path, String token) throws Exception {
        HttpURLConnection c = (HttpURLConnection) new URL(base + path).openConnection();
        try {
            c.setConnectTimeout(8000);
            c.setReadTimeout(12000);
            c.setInstanceFollowRedirects(false);
            c.setRequestProperty("Accept", "application/json");
            c.setRequestProperty("User-Agent", "KiteAndroid/" + BuildConfig.VERSION_NAME + " (Android)");
            if (token != null && !token.isEmpty()) c.setRequestProperty("Authorization", "Bearer " + token);
            int status = c.getResponseCode();
            InputStream in = status >= 400 ? c.getErrorStream() : c.getInputStream();
            ByteArrayOutputStream out = new ByteArrayOutputStream();
            if (in != null) {
                byte[] buf = new byte[8192];
                int n;
                // an answer of a megabyte is not what was asked for
                while ((n = in.read(buf)) > 0 && out.size() < (1 << 20)) out.write(buf, 0, n);
                in.close();
            }
            return new Answer(status, new String(out.toByteArray(), StandardCharsets.UTF_8));
        } finally {
            c.disconnect();
        }
    }
}
