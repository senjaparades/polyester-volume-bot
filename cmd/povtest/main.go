package main

import (
 "bytes"; "fmt"; "io"; "log"; "net/http"; "os"; "strings"; "time"
 "github.com/Fabric-Labs/polyester-sdk-go/auth"
)
func loadSecrets(path string){
 data,err:=os.ReadFile(path); if err!=nil{log.Fatal(err)}
 for _,line:=range strings.Split(string(data),"\n"){
  line=strings.TrimSpace(line)
  if strings.HasPrefix(line,"$env:"){
   p:=strings.SplitN(strings.TrimPrefix(line,"$env:"),"=",2)
   if len(p)==2{os.Setenv(strings.TrimSpace(p[0]),strings.Trim(strings.TrimSpace(p[1]),"\"'"))}
  }
 }
}
func call(method,url string,body []byte){
 creds,err:=auth.LoadCredentials(os.Getenv("POLYESTER_API_KEY_ID"),os.Getenv("POLYESTER_API_PRIVATE_KEY"),false)
 if err!=nil{log.Fatal(err)}
 headers,err:=auth.SignRequest(creds,method,url,body,"")
 if err!=nil{log.Fatal(err)}
 req,_:=http.NewRequest(method,url,bytes.NewReader(body))
 req.Header.Set("Content-Type","application/json")
 for k,v:=range headers{req.Header.Set(k,v)}
 // proxy via env
 tr:=&http.Transport{Proxy:http.ProxyFromEnvironment}
 resp,err:=(&http.Client{Transport:tr,Timeout:20*time.Second}).Do(req)
 if err!=nil{log.Fatal(err)}
 defer resp.Body.Close()
 b,_:=io.ReadAll(resp.Body)
 fmt.Printf("HTTP %d\n%s\n",resp.StatusCode,string(b))
}
func main(){
 loadSecrets(os.ExpandEnv("$HOME/workspace/polyester-slot-bot/secrets.ps1"))
 mode:=os.Args[1]
 if mode=="create"{
  id:=fmt.Sprintf("povtest-%d",time.Now().Unix())
  body:=[]byte(fmt.Sprintf(`{"trigger":{"symbol":"SOL-USDT","qty":"1","clientTriggerId":"%s","pov":{"side":"BUY","limitPrice":"61","participationRateBps":1000,"durationMs":300000}}}`,id))
  call("POST","https://api.testnet.polyester.com/v1/triggers",body)
 } else if mode=="list"{
  call("GET","https://api.testnet.polyester.com/v1/triggers?status=RUNNING",nil)
 } else if mode=="get"{
  call("GET","https://api.testnet.polyester.com/v1/triggers/"+os.Args[2],nil)
 }
}
