import com.huawei.it.roma.liveops.app.all.dao.project.OBSConfigBo;
import com.huawei.it.roma.liveops.app.service.project.resolve.ProjectPahtRuleResolver;
import com.huawei.it.roma.liveops.app.service.salt.S3Client;
import com.huawei.it.roma.liveops.app.config.Aes3StageEncryptConfig;
import com.huawei.it.roma.liveops.app.utils.Aes3StageEncryptUtil;
import com.huawei.it.roma.liveops.app.utils.SpringContextUtil;
import org.springframework.context.support.StaticApplicationContext;

/** Replace only installation-specific credentials with the loopback fixture. */
public final class KittingOracleFoundationResolver extends ProjectPahtRuleResolver {
    private final String endpoint;
    public KittingOracleFoundationResolver(String endpoint) { this.endpoint = endpoint; }

    public static void authorizeFixtureStorage(OBSConfigBo config, String endpoint) {
        String first = "3b4a96ccbc5adfa42501e38f6a6ee557";
        String second = "5177f821a38d0629bc87e53214bc9f41";
        String salt = "920c31192d18ff76d3abcd2568117a19";
        Aes3StageEncryptConfig cipher = new Aes3StageEncryptConfig();
        cipher.setFirst(first);
        cipher.setSecond(second);
        cipher.setSalt(salt);
        String workKey = Aes3StageEncryptUtil.getWorkSecKey(first,second,salt,"oracle-only-password-01234567890");
        if (workKey == null) throw new IllegalStateException("unable to prepare synthetic AES work key");
        cipher.setWorkSeckey(workKey);
        StaticApplicationContext context = new StaticApplicationContext();
        context.getBeanFactory().registerSingleton("fixtureCipher",cipher);
        SpringContextUtil.setActcontextValue(context);
        config.setHost(endpoint);
        config.setAccessKeyId(Aes3StageEncryptUtil.encrypt("oracle-public-id",cipher));
        config.setSecretAccesskey(Aes3StageEncryptUtil.encrypt("oracle-secret",cipher));
    }

    @Override protected S3Client getOBSClient(OBSConfigBo ignored) {
        S3Client client = new S3Client();
        client.init("oracle-public-id","oracle-secret",endpoint);
        return client;
    }
}
