// PhoneHotspot: turns Wi-Fi hotspot (tethering) on or off by calling
// Android's tethering service directly with the shell's rights (Shizuku).
// Run through rish:
//   CLASSPATH=/data/local/tmp/phone-hotspot.jar app_process /system/bin PhoneHotspot start|stop|info
// Prints one line "result=<code> <meaning>" and exits 0 on success.
// Experimental: the hidden API differs between Android versions, so every
// call is found by reflection and its parameters are filled by type.

import java.lang.reflect.Field;
import java.lang.reflect.Method;

public class PhoneHotspot {
    static final String LISTENER = "android.net.IIntResultListener";
    static final int TETHERING_WIFI = 0;

    static final String[] ERRORS = {
        "no error", "unknown interface", "service unavailable", "unsupported", "unavailable interface",
        "internal error", "tether interface error", "untether interface error", "enable forwarding error",
        "disable forwarding error", "iface config error", "provisioning failed", "dhcpserver error",
        "entitlement unknown", "no change tethering permission", "no access tethering permission",
        "unknown type", "unknown request", "duplicate request", "bad softap config"
    };

    static class Listener extends android.os.Binder {
        volatile Integer result;
        @Override
        protected boolean onTransact(int code, android.os.Parcel data, android.os.Parcel reply, int flags) {
            if (code == 1) { // onResult(int)
                data.enforceInterface(LISTENER);
                result = data.readInt();
                synchronized (this) { notifyAll(); }
                return true;
            }
            return super.onTransact(code, data, reply, flags);
        }
    }

    static Object connector() throws Exception {
        Class<?> sm = Class.forName("android.os.ServiceManager");
        Object binder = sm.getMethod("getService", String.class).invoke(null, "tethering");
        if (binder == null) throw new IllegalStateException("tethering service not found");
        Class<?> ib = Class.forName("android.os.IBinder");
        return Class.forName("android.net.ITetheringConnector$Stub").getMethod("asInterface", ib).invoke(null, binder);
    }

    static Object listenerProxy(Listener l) throws Exception {
        Class<?> ib = Class.forName("android.os.IBinder");
        return Class.forName(LISTENER + "$Stub").getMethod("asInterface", ib).invoke(null, l);
    }

    static void setField(Object o, String name, Object v) {
        try {
            Field f = o.getClass().getField(name);
            f.set(o, v);
            System.err.println("  set " + name + "=" + v);
        } catch (NoSuchFieldException e) {
            // not in this Android version
        } catch (Exception e) {
            System.err.println("  could not set " + name + ": " + e);
        }
    }

    static Object request() throws Exception {
        Object p = Class.forName("android.net.TetheringRequestParcel").getConstructor().newInstance();
        setField(p, "tetheringType", TETHERING_WIFI);
        setField(p, "exemptFromEntitlementCheck", true);
        setField(p, "showProvisioningUi", false);
        setField(p, "connectivityScope", 1); // global, i.e. shares mobile data
        setField(p, "uid", 2000);
        setField(p, "packageName", "com.android.shell");
        return p;
    }

    static Method find(Object target, String name) {
        Method best = null;
        for (Method m : target.getClass().getMethods()) {
            if (m.getName().equals(name) && (best == null || m.getParameterTypes().length > best.getParameterTypes().length)) {
                best = m;
            }
        }
        return best;
    }

    // fill fills a method's parameters by type: the request/int type, the caller
    // package as the first String, null for other Strings, our listener.
    static Object[] fill(Method m, Object req, Object listener) throws Exception {
        Class<?>[] ps = m.getParameterTypes();
        Object[] args = new Object[ps.length];
        boolean pkgDone = false;
        Class<?> lc = Class.forName(LISTENER);
        for (int i = 0; i < ps.length; i++) {
            Class<?> p = ps[i];
            if (req != null && p.isInstance(req)) args[i] = req;
            else if (p == int.class) args[i] = TETHERING_WIFI;
            else if (p == boolean.class) args[i] = false;
            else if (p == String.class) { args[i] = pkgDone ? null : "com.android.shell"; pkgDone = true; }
            else if (lc.isAssignableFrom(p)) args[i] = listener;
            else args[i] = null;
        }
        return args;
    }

    static String describe(Method m) {
        StringBuilder b = new StringBuilder(m.getName()).append("(");
        Class<?>[] ps = m.getParameterTypes();
        for (int i = 0; i < ps.length; i++) b.append(i > 0 ? ", " : "").append(ps[i].getName());
        return b.append(")").toString();
    }

    public static void main(String[] a) {
        String cmd = a.length > 0 ? a[0] : "info";
        try {
            Object c = connector();
            if (cmd.equals("info")) {
                for (Method m : c.getClass().getMethods()) {
                    String n = m.getName();
                    if (n.contains("ether")) System.out.println(describe(m));
                }
                Object p = Class.forName("android.net.TetheringRequestParcel").getConstructor().newInstance();
                for (Field f : p.getClass().getFields()) System.out.println("field " + f.getType().getName() + " " + f.getName());
                return;
            }
            Listener l = new Listener();
            Object lp = listenerProxy(l);
            Method m;
            Object[] args;
            if (cmd.equals("start")) {
                m = find(c, "startTethering");
                if (m == null) throw new IllegalStateException("no startTethering");
                args = fill(m, request(), lp);
            } else if (cmd.equals("stop")) {
                m = find(c, "stopTethering");
                if (m == null) throw new IllegalStateException("no stopTethering");
                args = fill(m, null, lp);
            } else {
                System.out.println("usage: PhoneHotspot start|stop|info");
                System.exit(2);
                return;
            }
            System.err.println("calling " + describe(m));
            m.invoke(c, args);
            synchronized (l) { if (l.result == null) l.wait(15000); }
            Integer r = l.result;
            if (r == null) {
                System.out.println("result=timeout no answer from the tethering service");
                System.exit(1);
            }
            String meaning = r >= 0 && r < ERRORS.length ? ERRORS[r] : "code " + r;
            System.out.println("result=" + r + " " + meaning);
            System.exit(r == 0 ? 0 : 1);
        } catch (java.lang.reflect.InvocationTargetException e) {
            System.out.println("result=exception " + e.getCause());
            System.exit(1);
        } catch (Throwable e) {
            System.out.println("result=exception " + e);
            System.exit(1);
        }
    }
}
