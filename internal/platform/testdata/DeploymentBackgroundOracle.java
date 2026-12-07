import com.huawei.it.roma.liveops.model.service.deploy.dialing.DialingTestTimerUtil;
import com.huawei.it.roma.liveops.model.service.deploy.executor.DeployPoolExecutor;
import com.huawei.it.roma.liveops.model.service.deploy.executor.ParameterSingleExecutor;
import com.huawei.it.roma.liveops.model.service.deploy.scheduler.util.DeployAllDeployUtil;
import com.huawei.it.roma.liveops.model.service.deploy.scheduler.util.DeployAllTaskUtil;
import java.lang.reflect.Field;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;

public class DeploymentBackgroundOracle {
    private static Field field(Object target, String name) throws Exception {
        Field field = target.getClass().getDeclaredField(name);
        field.setAccessible(true);
        return field;
    }

    private static void require(boolean ok, String label) {
        if (!ok) throw new AssertionError(label);
    }

    public static void main(String[] args) throws Exception {
        DeployAllDeployUtil deploy = new DeployAllDeployUtil();
        deploy.init();
        require(DeployAllDeployUtil.ins() == deploy, "deployment static binding");
        System.out.println("ORACLE DeployAllDeployUtil.init static-instance");
        DeployAllTaskUtil tasks = new DeployAllTaskUtil();
        tasks.init();
        require(DeployAllTaskUtil.ins() == tasks, "scheduler static binding");
        System.out.println("ORACLE DeployAllTaskUtil.init static-instance");

        DeployPoolExecutor pool = new DeployPoolExecutor();
        field(pool, "queueSize").set(pool, 2);
        field(pool, "corePoolSize").set(pool, 1);
        field(pool, "maxPoolSize").set(pool, 1);
        pool.init();
        try {
            require(DeployPoolExecutor.ins() == pool, "template pool binding");
            require("queued-result".equals(pool.submit(() -> "queued-result").get(5, TimeUnit.SECONDS)), "pool dispatch");
            System.out.println("ORACLE DeployPoolExecutor.init configured-queue-and-dispatch");
        } finally {
            ((ExecutorService) field(pool, "executor").get(pool)).shutdownNow();
        }

        ParameterSingleExecutor parameters = new ParameterSingleExecutor();
        field(parameters, "queueSize").set(parameters, 2);
        field(parameters, "maxPoolSize").set(parameters, 1);
        parameters.init();
        try {
            require(ParameterSingleExecutor.ins() == parameters, "parameter pool binding");
            CountDownLatch transferred = new CountDownLatch(1);
            parameters.execute(transferred::countDown);
            require(transferred.await(5, TimeUnit.SECONDS), "parameter runner dispatch");
            System.out.println("ORACLE ParameterSingleExecutor.init configured-single-queue");
        } finally {
            ((ExecutorService) field(parameters, "executorSingle").get(parameters)).shutdownNow();
        }

        CountDownLatch fired = new CountDownLatch(1);
        AtomicInteger callbacks = new AtomicInteger();
        long began = System.nanoTime();
        DialingTestTimerUtil.publish(() -> {
            callbacks.incrementAndGet();
            fired.countDown();
        }, 1);
        require(!fired.await(200, TimeUnit.MILLISECONDS), "dialing callback must wait");
        require(fired.await(5, TimeUnit.SECONDS), "dialing callback missing");
        require(TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - began) >= 950 && callbacks.get() == 1, "one-shot timer");
        System.out.println("ORACLE DialingTestTimerUtil$1.run delayed-once");
    }
}
