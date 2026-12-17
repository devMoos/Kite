package dev.kite.app;

import android.content.Context;
import android.content.SharedPreferences;
import android.security.keystore.KeyGenParameterSpec;
import android.security.keystore.KeyProperties;
import android.util.Base64;

import java.nio.charset.StandardCharsets;
import java.security.KeyStore;
import java.util.Arrays;
import java.util.LinkedHashSet;
import java.util.Set;

import javax.crypto.Cipher;
import javax.crypto.KeyGenerator;
import javax.crypto.SecretKey;
import javax.crypto.spec.GCMParameterSpec;

/**
 * What the app keeps on the phone: the address of the server, the sign-in
 * the dashboard holds (so that the background check can ask for
 * notifications) and which notifications were already shown.
 *
 * The sign-in is encrypted with a key that lives in the Android Keystore and
 * never leaves it, so a copy of the app's files is not a sign-in.
 */
final class Prefs {
    private static final String FILE = "kite";
    private static final String KEY_ALIAS = "kite_signin";

    private Prefs() {}

    private static SharedPreferences sp(Context c) {
        return c.getApplicationContext().getSharedPreferences(FILE, Context.MODE_PRIVATE);
    }

    static String server(Context c) {
        return sp(c).getString("server", "");
    }

    /** Saves the server and forgets what belonged to the one before. */
    static void setServer(Context c, String url) {
        sp(c).edit().clear().putString("server", url).apply();
    }

    static void forget(Context c) {
        sp(c).edit().clear().apply();
    }

    static boolean askedForNotifications(Context c) {
        return sp(c).getBoolean("asked_notify", false);
    }

    static void setAskedForNotifications(Context c) {
        sp(c).edit().putBoolean("asked_notify", true).apply();
    }

    private static SecretKey key() throws Exception {
        KeyStore ks = KeyStore.getInstance("AndroidKeyStore");
        ks.load(null);
        if (ks.containsAlias(KEY_ALIAS)) {
            return ((KeyStore.SecretKeyEntry) ks.getEntry(KEY_ALIAS, null)).getSecretKey();
        }
        KeyGenerator gen = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore");
        gen.init(new KeyGenParameterSpec.Builder(KEY_ALIAS, KeyProperties.PURPOSE_ENCRYPT | KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .build());
        return gen.generateKey();
    }

    /** The sign-in the dashboard holds, or "" when nobody is signed in. */
    static String token(Context c) {
        String stored = sp(c).getString("token", "");
        if (stored.isEmpty()) return "";
        try {
            byte[] all = Base64.decode(stored, Base64.NO_WRAP);
            Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
            cipher.init(Cipher.DECRYPT_MODE, key(), new GCMParameterSpec(128, Arrays.copyOfRange(all, 0, 12)));
            return new String(cipher.doFinal(all, 12, all.length - 12), StandardCharsets.UTF_8);
        } catch (Exception e) {
            return "";
        }
    }

    /** Returns true when the sign-in changed. */
    static boolean setToken(Context c, String token) {
        if (token == null) token = "";
        if (token.equals(token(c))) return false;
        SharedPreferences.Editor e = sp(c).edit();
        // another account: its notifications start from now
        e.remove("seen").remove("primed");
        if (token.isEmpty()) {
            e.remove("token").apply();
            return true;
        }
        try {
            Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
            cipher.init(Cipher.ENCRYPT_MODE, key());
            byte[] iv = cipher.getIV();
            byte[] body = cipher.doFinal(token.getBytes(StandardCharsets.UTF_8));
            byte[] all = new byte[iv.length + body.length];
            System.arraycopy(iv, 0, all, 0, iv.length);
            System.arraycopy(body, 0, all, iv.length, body.length);
            e.putString("token", Base64.encodeToString(all, Base64.NO_WRAP)).apply();
        } catch (Exception ex) {
            // without the keystore there is no background check; the app itself still works
            e.remove("token").apply();
        }
        return true;
    }

    /** Whether the notifications that existed at sign-in were already skipped. */
    static boolean primed(Context c) {
        return sp(c).getBoolean("primed", false);
    }

    static Set<String> seen(Context c) {
        String s = sp(c).getString("seen", "");
        Set<String> out = new LinkedHashSet<>();
        if (!s.isEmpty()) out.addAll(Arrays.asList(s.split(",")));
        return out;
    }

    /** Remembers the newest 200 notifications that were shown or skipped. */
    static void setSeen(Context c, Set<String> ids) {
        String[] all = ids.toArray(new String[0]);
        int from = Math.max(0, all.length - 200);
        StringBuilder b = new StringBuilder();
        for (int i = from; i < all.length; i++) {
            if (b.length() > 0) b.append(',');
            b.append(all[i]);
        }
        sp(c).edit().putString("seen", b.toString()).putBoolean("primed", true).apply();
    }
}
