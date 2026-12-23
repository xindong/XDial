package com.xd.xdial.android;

import org.junit.Test;

public final class FailureReasonTest {
 @Test
 public void explainsRuleAndDownloadErrors(){
  String rule="rule set \"国内网站\" is unavailable and has no valid local copy: protected resource fetch failed: Get \"https://rules.example.com\": remote host could not be resolved";
  equal("规则下载失败",FailureReason.headline(rule));
  equal("规则「国内网站」：无法解析 rules.example.com 的地址",FailureReason.describe(rule,false));
  equal("规则「公司\"内网\"」：本机还没有离线副本",FailureReason.describe("rule set \"公司\\\"内网\\\"\" is unavailable and has no valid local copy: resource has no valid offline cache",false));
  equal("rules.example.com 返回 HTTP 404",FailureReason.describe("Get \"https://rules.example.com\": HTTP 404",false));
  equal("",FailureReason.headline("something new happened"));
  equal("something new happened",FailureReason.describe("something new happened",false));
  equal("",FailureReason.describe("",true));
 }
 private static void equal(String want,String got){if(!want.equals(got))throw new AssertionError(got);}
}
