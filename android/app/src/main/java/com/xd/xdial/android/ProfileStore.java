package com.xd.xdial.android;

import android.content.Context;
import android.security.keystore.KeyGenParameterSpec;
import android.security.keystore.KeyProperties;
import android.util.AtomicFile;
import java.io.*;
import java.nio.charset.StandardCharsets;
import java.security.KeyStore;
import javax.crypto.*;
import javax.crypto.spec.GCMParameterSpec;
import libbox.Libbox;

// Keep the entire profile encrypted: protocol URLs may themselves carry secrets.
final class ProfileStore {
 private final AtomicFile file,legacy;
 private final Context context;
 private static final byte[] LIBRARY_AAD="xdial-profile-library-v3".getBytes(StandardCharsets.UTF_8);
 ProfileStore(Context c) {
  this(c.getNoBackupFilesDir(),c.getApplicationContext());
 }
 private ProfileStore(File directory) {
  this(directory,null);
 }
 private ProfileStore(File directory,Context context){
  this.context=context;
  file=new AtomicFile(new File(directory,"profiles.enc"));
  legacy=new AtomicFile(new File(directory,"profile.enc"));
 }
 static synchronized javax.crypto.SecretKey key() throws Exception {return key(true);}
 private static synchronized javax.crypto.SecretKey key(boolean create) throws Exception {
  KeyStore store = KeyStore.getInstance("AndroidKeyStore"); store.load(null);
  if (!store.containsAlias("xdial-profile")) {
   if(!create)throw new IOException("Encrypted configuration key unavailable");
   KeyGenerator generator = KeyGenerator.getInstance("AES", "AndroidKeyStore");
   generator.init(new KeyGenParameterSpec.Builder("xdial-profile", KeyProperties.PURPOSE_ENCRYPT | KeyProperties.PURPOSE_DECRYPT)
    .setBlockModes(KeyProperties.BLOCK_MODE_GCM).setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE).build());
   generator.generateKey();
  }
  return (javax.crypto.SecretKey)store.getKey("xdial-profile", null);
 }
 void save(String text) throws Exception {
  synchronized(ProfileStore.class){String library=readLibrary();writeEdit(library,Libbox.applyProfileLibraryRuntime(library,text));}
 }
 void saveScenarioDraft(String expected,String draft)throws Exception{
  synchronized(ProfileStore.class){
   if(TunnelService.active||TunnelService.settingUp)throw new IOException("Connection active");
   String before=readLibrary();EmployeeCatalog catalog=new EmployeeCatalog(before);
   if(!catalog.full().equals(expected))throw new IOException("Stale scenario draft");
   ScenarioSubscriptions.runtime(draft);String after=Libbox.applyProfileLibraryRuntime(before,draft);
   if(catalog.enabled()){EmployeeCatalog next=new EmployeeCatalog(after);if(!next.enabled()||!catalog.members.equals(next.members)||!catalog.settings.toString().equals(next.settings.toString())||!catalog.selected().equals(next.selected()))throw new IOException("Employee catalog changed");}
   writeLibrary(after);
  }
 }
 void saveIdleScenario(String text)throws Exception{
  synchronized(ProfileStore.class){if(TunnelService.active||TunnelService.settingUp)throw new IOException("Connection is active");ScenarioSubscriptions.runtime(text);save(text);}
 }
 void saveIdleResource(String expected,String draft)throws Exception{
  synchronized(MobileSelection.class){
   synchronized(ProfileStore.class){
    if(TunnelService.active||TunnelService.settingUp)throw new IOException("Connection is active");
    if(!expected.equals(load()))throw new IOException("Configuration changed; reopen editor");
    save(draft);
   }
   MobileSelection.invalidate();
  }
 }
 void restoreDefaults()throws Exception{
  synchronized(MobileSelection.class){synchronized(ProfileStore.class){if(TunnelService.active||TunnelService.settingUp)throw new IOException("Connection active");String seed=CompanyPresetInstaller.bundledProfile(context);if(seed.isEmpty())throw new IOException("Preset missing");String fresh=Libbox.newProfileLibrary(seed);Libbox.profileLibrarySummary(fresh);writeLibrary(fresh);}MobileSelection.invalidate();}
 }
 void saveSelection(String text)throws Exception{
  synchronized(ProfileStore.class){String library=readLibrary();writeEdit(library,Libbox.applyProfileLibrarySelection(library,text));}
 }
 private void writeEdit(String before,String after)throws Exception{new EmployeeCatalog(before).guardEdit(after);writeLibrary(after);}
 EmployeeCatalog catalog()throws Exception{synchronized(ProfileStore.class){return new EmployeeCatalog(readLibrary());}}
 String load() throws Exception {return catalog().full();}
 void forgetVpnAccount(String original,String id)throws Exception{
  org.json.JSONObject draft=new org.json.JSONObject(original),target=null;
  org.json.JSONArray lines=draft.getJSONArray("lines");
  for(int index=0;index<lines.length();index++){
   org.json.JSONObject line=lines.getJSONObject(index);
   if(!id.equals(line.getString("id")))continue;
   if(id.isEmpty()||target!=null||!"vpn".equals(line.optString("type")))throw new IOException("Invalid account");
   target=line;
  }
  if(target==null||(target.optString("vpn_username").isEmpty()&&target.optString("vpn_password").isEmpty()))throw new IOException("No saved account");
  target.remove("vpn_username");target.remove("vpn_password");
  saveIdleResource(original,draft.toString());
 }
 void setEmployeeCatalog(boolean enabled)throws Exception{
  synchronized(ProfileStore.class){
   if(TunnelService.active)throw new IOException("Disconnect before changing scenario catalogs");
   String before=readLibrary(),after=new EmployeeCatalog(before).toggle(before,enabled);if(!after.equals(before))writeLibrary(after);
  }
 }
 String librarySnapshot()throws Exception{synchronized(ProfileStore.class){return readLibrary();}}
 String remoteSource(String id)throws Exception{synchronized(ProfileStore.class){return Libbox.profileLibraryRemoteSource(readLibrary(),id);}}
 String summary()throws Exception{synchronized(ProfileStore.class){return Libbox.profileLibrarySummary(readLibrary());}}
 String prepareTailscale()throws Exception{
  synchronized(ProfileStore.class){String before=readLibrary();if(new EmployeeCatalog(before).enabled())throw new IOException("Switch to all scenarios before account setup");org.json.JSONObject result=new org.json.JSONObject(Libbox.prepareProfileLibraryTailscaleSetup(before));writeLibrary(result.getString("library"));return result.getString("line_id");}
 }
 void selectSource(String id)throws Exception{synchronized(ProfileStore.class){writeLibrary(Libbox.selectProfileLibrarySource(readLibrary(),id));}}
 void removeSource(String id)throws Exception{
  synchronized(ProfileStore.class){
   String before=readLibrary();EmployeeCatalog catalog=new EmployeeCatalog(before);
   boolean removesCatalog=catalog.settings!=null&&id.equals(catalog.settings.optString("source"));
   if(removesCatalog&&catalog.enabled())throw new IOException("Switch to all scenarios before removing the preset");
   String after=Libbox.removeProfileLibrarySource(before,id);
   if(removesCatalog){org.json.JSONObject runtime=new org.json.JSONObject(Libbox.profileLibraryRuntime(after));runtime.remove(EmployeeCatalog.KEY);after=Libbox.applyProfileLibraryRuntime(after,runtime.toString());}
   writeLibrary(after);
  }
 }
 String identityNamespace(String base,String namespace)throws Exception{
  synchronized(ProfileStore.class){return Libbox.resolveProfileLibraryIdentityNamespace(readLibrary(),base,namespace);}
 }
 String preview(String content,String name,String updatingID)throws Exception{
  synchronized(ProfileStore.class){return Libbox.previewNativeProfileImport(readLibrary(),content,name,updatingID);}
 }
 void commitPreview(String preview)throws Exception{
  synchronized(ProfileStore.class){if(TunnelService.active)throw new IOException("Connection is active");String before=readLibrary();writeEdit(before,Libbox.commitProfileLibraryPreview(before,preview));}
 }
 String previewCompanyPreset(CompanyPreset preset)throws Exception{
  synchronized(ProfileStore.class){
   String before=readLibrary();
   org.json.JSONObject preview=new org.json.JSONObject(Libbox.previewNativeProfileImport(before,preset.profile.toString(),CompanyPreset.NAME,""));
   String candidate=preset.apply(preview.getString("library"),preview.getString("source_id"));
   String editing=new org.json.JSONObject(Libbox.profileLibrarySummary(before)).getString("editing_id");
   preview.put("library",Libbox.selectProfileLibrarySource(candidate,editing));return preview.toString();
  }
 }
 void repairCompanyPreset(CompanyPreset preset,String sourceID)throws Exception{
  synchronized(ProfileStore.class){
   if(TunnelService.active)throw new IOException("Connection is active");
   String before=readLibrary(),after=preset.apply(before,sourceID);
   if(!before.equals(after))writeLibrary(after);
  }
 }
 private static boolean storeAbsent(AtomicFile store){
  File base=store.getBaseFile();
  for(String suffix:new String[]{"",".bak",".new"})if(!java.nio.file.Files.notExists(new File(base+suffix).toPath(),java.nio.file.LinkOption.NOFOLLOW_LINKS))return false;
  return true;
 }
 private String readLibrary()throws Exception{
  if(!storeAbsent(file)){
   String library=decrypt(file.readFully(),true);Libbox.profileLibrarySummary(library);return library;
  }
  String initial;
  if(!storeAbsent(legacy))initial=decrypt(readLegacy(),false);
  else initial=context==null?"":CompanyPresetInstaller.initialProfile(context);
  String library=Libbox.newProfileLibrary(initial);writeLibrary(library);return library;
 }
 private byte[] readLegacy()throws Exception{
  // AtomicFile.openRead may restore/delete legacy backups. Migration reads the
  // last committed backup when present without modifying any old file.
  File backup=new File(legacy.getBaseFile()+".bak"),source=backup.exists()?backup:legacy.getBaseFile();
  try(InputStream input=new FileInputStream(source);ByteArrayOutputStream output=new ByteArrayOutputStream()){
   byte[] buffer=new byte[8192];int count;while((count=input.read(buffer))!=-1){if(output.size()+count>8*1024*1024+28)throw new IOException("Legacy configuration exceeds limit");output.write(buffer,0,count);}return output.toByteArray();
  }
 }
 private void writeLibrary(String text) throws Exception {
  Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding"); cipher.init(Cipher.ENCRYPT_MODE, key());
  cipher.updateAAD(LIBRARY_AAD);
  byte[] encrypted = cipher.doFinal(text.getBytes(StandardCharsets.UTF_8));
  FileOutputStream out = file.startWrite();
  try { out.write(cipher.getIV()); out.write(encrypted); file.finishWrite(out); }
  catch (Exception e) { file.failWrite(out); throw e; }
 }
 private String decrypt(byte[] bytes,boolean library) throws Exception {
  if (bytes.length < 28) throw new IOException("Invalid encrypted profile");
  Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
  cipher.init(Cipher.DECRYPT_MODE, key(false), new GCMParameterSpec(128, bytes, 0, 12));
  if(library)cipher.updateAAD(LIBRARY_AAD);
  return new String(cipher.doFinal(bytes, 12, bytes.length - 12), StandardCharsets.UTF_8);
 }
 // Isolated, non-secret acceptance records exercise the real Android Keystore
 // and AtomicFile path. Never corrupt or overwrite the user's configuration.
 static String verify(Context context)throws Exception{
  File directory=new File(context.getNoBackupFilesDir(),"library-acceptance-"+java.util.UUID.randomUUID());
  if(!directory.mkdir())throw new IOException("Acceptance directory unavailable");
  ProfileStore store=new ProfileStore(directory);
  try{
   String fixture="{\"lines\":[{\"id\":\"direct\",\"type\":\"direct\",\"enabled\":true}],\"scenarios\":[{\"id\":\"old\",\"name\":\"Fixture\",\"default_line_id\":\"direct\"}],\"active_scenario_id\":\"old\",\"custom_fixture\":7}";
   Cipher cipher=Cipher.getInstance("AES/GCM/NoPadding");cipher.init(Cipher.ENCRYPT_MODE,key());byte[] encrypted=cipher.doFinal(fixture.getBytes(StandardCharsets.UTF_8));
   FileOutputStream out=store.legacy.startWrite();try{out.write(cipher.getIV());out.write(encrypted);store.legacy.finishWrite(out);}catch(Exception e){store.legacy.failWrite(out);throw e;}
   byte[] before=store.legacy.readFully();
   File backup=new File(store.legacy.getBaseFile()+".bak");try(FileOutputStream copy=new FileOutputStream(backup)){copy.write(before);}
   org.json.JSONObject runtime=new org.json.JSONObject(store.load());
   if(!runtime.getString("active_scenario_id").equals("old")||runtime.getInt("custom_fixture")!=7)throw new IOException("Migration lost selection");
   runtime.put("mobile_automatic",false);store.save(runtime.toString());
   if(new org.json.JSONObject(new ProfileStore(directory).load()).getBoolean("mobile_automatic"))throw new IOException("Library write not persisted");
   if(!java.util.Arrays.equals(before,java.nio.file.Files.readAllBytes(store.legacy.getBaseFile().toPath()))||!java.util.Arrays.equals(before,java.nio.file.Files.readAllBytes(backup.toPath())))throw new IOException("Legacy file or backup changed");
   byte[] corrupt=store.file.readFully();corrupt[corrupt.length-1]^=1;
   out=store.file.startWrite();try{out.write(corrupt);store.file.finishWrite(out);}catch(Exception e){store.file.failWrite(out);throw e;}
   boolean rejected=false;try{new ProfileStore(directory).load();}catch(javax.crypto.AEADBadTagException expected){rejected=true;}
   if(!rejected)throw new IOException("Corrupt library fell back to legacy");
   return "配置库迁移、旧文件保留、重读、损坏拒绝：通过";
  }finally{store.file.delete();store.legacy.delete();directory.delete();}
 }
}
